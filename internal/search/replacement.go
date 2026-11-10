package search

import (
	"context"
	"errors"
	"math"
	"strconv"
	"unicode/utf8"
)

// ErrReplacement отличает неверный шаблон/группу от синтаксиса самого regexp.
// Ошибка не содержит пользовательского шаблона или имени группы.
var ErrReplacement = errors.New("некорректный шаблон замены или неизвестная группа")

// replacementPart адресует literal bytes шаблона либо номер capture, без копии текста.
type replacementPart struct {
	first, last int
	group       int
}

// Replacement — проверенный план $1/${name}/$$. Один owner удерживает template
// и RAM credit до Close; размер результата не ограничивается размером шаблона.
type Replacement struct {
	// template/parts заимствуют owned текст caller до Close; groups фиксирует captures.
	template string
	parts    []replacementPart
	groups   int
	// release удерживает допуск, closed запрещает вызовы после освобождения.
	release func()
	closed  bool
}

// NewReplacement проверяет template до изменения root. ctx задаёт отмену,
// names содержит имена групп с group 0 на позиции 0, admit допускает таблицы
// до make/map. Имена должны происходить из подтверждённого regexp matcher.
// Возвращает owned план либо ErrInvalid/ErrResource/ошибку допуска без текста
// в диагностике. Неизвестные группы ошибочны, повторное имя означает первую группу.
func NewReplacement(ctx context.Context, template string, names []string, admit Admission) (plan *Replacement, failure error) {
	defer func() {
		if errors.Is(failure, ErrInvalid) {
			failure = errors.Join(ErrReplacement, failure)
		}
	}()
	if ctx == nil || admit == nil || len(names) == 0 || names[0] != "" || !utf8.ValidString(template) {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if uint64(len(names)) > (math.MaxUint64-65536)/128 {
		return nil, ErrResource
	}
	base := 128*uint64(len(names)) + 65536
	if uint64(len(template)) > (math.MaxUint64-base)/64 {
		return nil, ErrResource
	}
	release, err := admit(ctx, base+64*uint64(len(template)))
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, ErrInvalid
	}
	p := &Replacement{template: template, groups: len(names), release: release}
	valid := false
	defer func() {
		if !valid {
			p.Close()
		}
	}()
	groups := make(map[string]int, len(names))
	for id, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if name != "" {
			if _, exists := groups[name]; !exists {
				groups[name] = id
			}
		}
	}
	resolve := func(ref string) (int, error) {
		if ref == "" {
			return 0, ErrInvalid
		}
		numeric := true
		for i := range len(ref) {
			if ref[i] < '0' || ref[i] > '9' {
				numeric = false
				break
			}
		}
		if numeric {
			id, err := strconv.ParseUint(ref, 10, 64)
			if err != nil || id >= uint64(len(names)) {
				return 0, ErrInvalid
			}
			return int(id), nil
		}
		id, exists := groups[ref]
		if !exists {
			return 0, ErrInvalid
		}
		return id, nil
	}
	first := 0
	for i := 0; i < len(template); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if template[i] != '$' {
			i++
			continue
		}
		if i > first {
			p.parts = append(p.parts, replacementPart{first: first, last: i, group: -1})
		}
		if i+1 == len(template) {
			return nil, ErrInvalid
		}
		if template[i+1] == '$' {
			p.parts = append(p.parts, replacementPart{first: i, last: i + 1, group: -1})
			i += 2
			first = i
			continue
		}
		start, end := i+1, i+1
		if template[start] == '{' {
			start++
			end = start
			for end < len(template) && template[end] != '}' {
				if end%4096 == 0 {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
				}
				end++
			}
			if end == len(template) {
				return nil, ErrInvalid
			}
			i = end + 1
		} else {
			for end < len(template) && template[end] >= '0' && template[end] <= '9' {
				end++
			}
			if end == start {
				return nil, ErrInvalid
			}
			i = end
		}
		id, err := resolve(template[start:end])
		if err != nil {
			return nil, err
		}
		p.parts = append(p.parts, replacementPart{group: id})
		first = i
	}
	if first < len(template) {
		p.parts = append(p.parts, replacementPart{first: first, last: len(template), group: -1})
	}
	valid = true
	return p, nil
}

// Close освобождает credit и ссылки на шаблон; повтор безопасен. Файлового I/O нет.
func (p *Replacement) Close() {
	if p == nil || p.closed {
		return
	}
	p.closed = true
	p.template = ""
	p.parts = nil
	if p.release != nil {
		p.release()
		p.release = nil
	}
}

// Emit разворачивает одно совпадение потоково. ctx задаёт отмену, captures —
// подтверждённые UTF-8 ranges всех групп, lineBytes — размер исходной строки.
// literal заимствует ≤64 КиБ полных UTF-8 bytes шаблона; capture получает range
// исходной строки для bounded чтения. Неучаствующая/пустая группа не выдаёт bytes.
// Возвращает ошибку границ до первого callback либо ошибку callback/контекста;
// caller публикует результат только после успешной подготовки всей области.
func (p *Replacement) Emit(ctx context.Context, captures []Capture, lineBytes uint64, literal func([]byte) error, capture func(uint64, uint64) error) error {
	if p == nil || p.closed || ctx == nil || literal == nil || capture == nil || len(captures) != p.groups {
		return ErrInvalid
	}
	if captures[0].Start < 0 {
		return ErrInvalid
	}
	for _, c := range captures {
		if c.Start < -1 || c.End < c.Start || c.Start == -1 && c.End != -1 || c.Start >= 0 && uint64(c.End) > lineBytes {
			return ErrInvalid
		}
	}
	for _, part := range p.parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if part.group >= 0 {
			c := captures[part.group]
			if c.Start >= 0 && c.End > c.Start {
				if err := capture(uint64(c.Start), uint64(c.End)); err != nil {
					return err
				}
			}
			continue
		}
		for first := part.first; first < part.last; {
			if err := ctx.Err(); err != nil {
				return err
			}
			end := min(part.last, first+(64<<10))
			for end < part.last && !utf8.RuneStart(p.template[end]) {
				end--
			}
			if err := literal([]byte(p.template[first:end])); err != nil {
				return err
			}
			first = end
		}
	}
	return nil
}
