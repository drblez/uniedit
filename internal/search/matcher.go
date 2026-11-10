package search

import (
	"bytes"
	"context"
	"math"
	"regexp"
	"unicode/utf8"
)

// Capture — полуоткрытый UTF-8 диапазон группы в строке. Участвовавшая пустая
// группа имеет Start == End; неучаствовавшая имеет оба смещения -1.
type Capture struct {
	// Start и End измеряются байтами от начала входной строки.
	Start, End int
}

// LineMatch заимствует Captures только до возврата обработчика.
type LineMatch struct {
	// Match — основной UTF-8 диапазон относительно начала строки.
	Match Match
	// Captures включает группу 0 и все группы выражения, включая неучаствовавшие.
	Captures []Capture
}

// Matcher удерживает проверенный запрос и его резерв памяти; Close завершает владение.
// Один экземпляр используется последовательно, не разделяется между работниками.
type Matcher struct {
	// request задаёт семантику, admit подтверждает память до текущих аллокаций.
	request SearchRequest
	admit   Admission
	// expression — скомпилированная программа; release удерживает её кредит до Close.
	expression *regexp.Regexp
	release    func()
	// closed запрещает работу после освобождения программы и её ресурса.
	closed bool
}

// NewMatcher проверяет request и резервирует память через admit до подготовки
// образца. ctx управляет отменой. Возвращает matcher либо ошибку синтаксиса/ресурса;
// вызывающий обязан закрыть успешный результат после окончания поиска.
func NewMatcher(ctx context.Context, request SearchRequest, admit Admission) (*Matcher, error) {
	if ctx == nil || admit == nil || !utf8.ValidString(request.Pattern) || (!request.Regexp && request.Pattern == "") || request.RegexpCallBudget < 0 {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m := &Matcher{request: request, admit: admit}
	if request.Regexp {
		if err := m.compileRegexp(ctx); err != nil {
			return nil, err
		}
	} else {
		// KMP хранит rune, prefix, offsets и левые word-флаги; число rune ≤ bytes.
		if uint64(len(request.Pattern)) > (math.MaxUint64-4096)/128 {
			return nil, ErrResource
		}
		release, err := admit(ctx, uint64(len(request.Pattern))*128+4096)
		if err != nil {
			return nil, err
		}
		if release == nil {
			return nil, ErrInvalid
		}
		m.release = release
	}
	return m, nil
}

// Close освобождает резерв подготовленного образца; повтор безопасен.
func (m *Matcher) Close() {
	if m == nil || m.closed {
		return
	}
	m.closed = true
	m.expression = nil
	m.request.Pattern = ""
	if m.release != nil {
		m.release()
		m.release = nil
	}
}

// GroupNames выдаёт имена скомпилированных regexp captures по порядку, включая
// пустое имя group 0. ctx задаёт отмену, emit заимствует строку до возврата.
// Возвращает ошибку callback/контекста/режима; parse/compile уже выполнены
// владельцем внутри ComputeGate. Полной дополнительной копии имён не создаёт.
func (m *Matcher) GroupNames(ctx context.Context, emit func(uint64, string) error) error {
	if m == nil || m.closed || m.expression == nil || ctx == nil || emit == nil {
		return ErrInvalid
	}
	for id, name := range m.expression.SubexpNames() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := emit(uint64(id), name); err != nil {
			return err
		}
	}
	return nil
}

// ScanLine находит все совпадения в UTF-8 text без EOL. ctx задаёт отмену, gate
// изолирует непрерываемый regexp; emit синхронно получает заимствованные captures.
// Возвращает ошибку ресурса/контекста/gate/emit; ошибочный вызов не означает полноту строки.
func (m *Matcher) ScanLine(ctx context.Context, text []byte, gate ComputeGate, emit func(LineMatch) error) error {
	if m == nil || m.closed || ctx == nil || emit == nil {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.request.Regexp {
		return m.scanRegexp(ctx, text, gate, emit)
	}
	return Scan(ctx, func(send func([]byte) error) error { return send(text) }, Request{
		Pattern: m.request.Pattern, CaseSensitive: m.request.CaseSensitive, WholeWord: m.request.WholeWord,
	}, func(match Match) error {
		return emit(LineMatch{Match: match, Captures: []Capture{{int(match.Start), int(match.End)}}})
	})
}

// ScanStream находит все буквальные совпадения без материализации длинной строки.
// ctx управляет отменой, stream передаёт UTF-8 порции, emit получает диапазоны
// относительно начала потока. Возвращает ошибки входа/контекста/callback; regexp
// отвергается, поскольку его stdlib API требует отдельного допуска полного входа.
func (m *Matcher) ScanStream(ctx context.Context, stream func(func([]byte) error) error, emit func(Match) error) error {
	if m == nil || m.closed || m.request.Regexp {
		return ErrInvalid
	}
	return Scan(ctx, stream, Request{Pattern: m.request.Pattern, CaseSensitive: m.request.CaseSensitive, WholeWord: m.request.WholeWord}, emit)
}

// ScanPrepared ищет literal во всей подготовленной UTF-8 строке. ctx задаёт
// отмену, line заимствована, emit получает исходные полуоткрытые byte ranges.
// Короткий exact образец в resident строке использует bytes.Index без rune/KMP
// аллокаций на каждой строке; прочие случаи сохраняют общий потоковый matcher.
// Ограничена лишь оптимизированная рабочая ветка, не размер запроса/строки.
// Возвращает ошибку контекста/UTF-8/emit; перекрывающиеся hits не пропускаются.
func (m *Matcher) ScanPrepared(ctx context.Context, line PreparedLine, emit func(Match) error) error {
	if m == nil || m.closed || m.request.Regexp || ctx == nil || emit == nil {
		return ErrInvalid
	}
	if m.request.CaseSensitive && !m.request.WholeWord && len(m.request.Pattern) <= 64 && line.scratch == nil {
		// Проверка UTF-8 не нужна: образец — корректный UTF-8, поэтому побайтовый
		// поиск в проекции с недопустимыми байтами совпадает с посимвольным Scan.
		if uint64(len(line.short)) != line.Bytes {
			return ErrInvalid
		}
		pattern := []byte(m.request.Pattern)
		for first := 0; first <= len(line.short); {
			if err := ctx.Err(); err != nil {
				return err
			}
			found := bytes.Index(line.short[first:], pattern)
			if found < 0 {
				return nil
			}
			first += found
			if err := emit(Match{Start: uint64(first), End: uint64(first + len(pattern))}); err != nil {
				return err
			}
			first++
		}
		return nil
	}
	return m.ScanStream(ctx, func(send func([]byte) error) error { return line.Stream(ctx, send) }, emit)
}
