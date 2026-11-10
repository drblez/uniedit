// Package structured обрабатывает структурные форматы потоково, сохраняя
// исходные координаты и лексемы. Незавершённый результат всегда остаётся draft.
package structured

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
)

// Admission допускает n bytes рабочей памяти до выделения; ctx управляет отменой.
// Возвращённый release вызывается ровно один раз; ошибка запрещает подготовку.
type Admission func(context.Context, uint64) (func(), error)

// Position адресует UTF-8 вход: Offset с нуля, Line/Column с единицы.
// Column измеряется Unicode scalar values, CRLF считается одним переводом строки.
type Position struct{ Offset, Line, Column uint64 }

// SyntaxError описывает грамматическую ошибку без текста исходного документа.
// Position указывает исходную позицию, Reason содержит только фиксированный код.
type SyntaxError struct {
	Position Position
	Reason   string
}

// Error возвращает безопасное сообщение с исходными координатами ошибки.
func (e *SyntaxError) Error() string {
	return fmt.Sprintf("структура: строка %d, позиция %d (%s)", e.Position.Line, e.Position.Column, e.Reason)
}

// JSONEvent описывает скаляр или закрытый контейнер исходного входа.
// Kind задаёт тип, Key отличает ключ, Depth — глубину; [Start,End) включает кавычки.
// Match означает совпадение декодированного текста с Query; данные не копируются.
type JSONEvent struct {
	Kind       string
	Key, Match bool
	Depth      uint64
	Start, End Position
}

// JSONQuery задаёт буквальный Pattern и роли Keys/Values; регистр учитывается.
// Pattern не преобразуется в regexp; память его автомата проходит admission.
type JSONQuery struct {
	Pattern      string
	Keys, Values bool
}

// JSONOptions задаёт физический JSONL режим, admission, запрос и callback.
// Visit синхронно заимствует event, его ошибка/ctx отменяют весь draft.
// Admit обязателен: фиксированный рабочий буфер и каждый уровень допускаются заранее.
type JSONOptions struct {
	// Progress заимствует исходную позицию каждые 64 КиБ; ошибка отменяет draft.
	Progress func(Position) error
	Lines    bool
	Admit    Admission
	Query    *JSONQuery
	Visit    func(JSONEvent) error
}

// ValidateJSON проверяет весь UTF-8 input согласно opts, сохраняя исходные
// позиции JSONL. ctx отменяет чтение; nil означает только полный успешный разбор.
func ValidateJSON(ctx context.Context, input io.Reader, opts JSONOptions) error {
	return processJSON(ctx, input, io.Discard, opts, false)
}

// jsonFrame хранит один уровень грамматики с отдельным admission lease.
type jsonFrame struct {
	kind     byte
	state    uint8
	start    Position
	nonempty bool
}

// jsonParser владеет bounded reader/writer и стеком; скаляры не материализуются.
type jsonParser struct {
	stackRelease func()
	ctx          context.Context
	input        *bufio.Reader
	output       *bufio.Writer
	opts         JSONOptions
	pos          Position
	cr           bool
	format       bool
	frames       []jsonFrame
	done, any    bool
	matcher      *jsonMatcher
}

// processJSON — единый потоковый разбор для проверки, форматирования и запросов.
func processJSON(ctx context.Context, input io.Reader, output io.Writer, opts JSONOptions, format bool) (failure error) {
	if ctx == nil || input == nil || output == nil || opts.Admit == nil {
		return errors.New("структура: неверные параметры")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	release, err := opts.Admit(ctx, 160<<10)
	if err != nil {
		return err
	}
	if release == nil {
		return errors.New("структура: нет допуска памяти")
	}
	defer release()
	p := &jsonParser{ctx: ctx, input: bufio.NewReaderSize(input, 64<<10), output: bufio.NewWriterSize(output, 64<<10), opts: opts, pos: Position{Line: 1, Column: 1}, format: format}
	defer func() {
		if p.stackRelease != nil {
			p.stackRelease()
		}
	}()
	if opts.Query != nil {
		p.matcher, err = newJSONMatcher(ctx, opts.Query, opts.Admit)
		if err != nil {
			return err
		}
		defer p.matcher.close()
	}
	if err = p.parse(); err != nil {
		return err
	}
	return p.output.Flush()
}

// problem создаёт фиксированную диагностику текущей исходной позиции.
func (p *jsonParser) problem(reason string) error {
	return &SyntaxError{Position: p.pos, Reason: reason}
}

// peek возвращает один byte без сдвига исходной позиции.
func (p *jsonParser) peek() (byte, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	b, err := p.input.Peek(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

// take учитывает UTF-8 scalar columns и CRLF без повторного номера строки.
func (p *jsonParser) take() (byte, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	b, err := p.input.ReadByte()
	if err != nil {
		return 0, err
	}
	if p.pos.Offset == math.MaxUint64 || p.pos.Line == math.MaxUint64 || p.pos.Column == math.MaxUint64 {
		return 0, p.problem("координата переполнена")
	}
	p.pos.Offset++
	if b == '\r' {
		p.pos.Line++
		p.pos.Column = 1
		p.cr = true
	} else if b == '\n' {
		if !p.cr {
			p.pos.Line++
		}
		p.pos.Column = 1
		p.cr = false
	} else {
		if b&0xc0 != 0x80 {
			p.pos.Column++
		}
		p.cr = false
	}
	if p.pos.Offset%(64<<10) == 0 && p.opts.Progress != nil {
		if err = p.opts.Progress(p.pos); err != nil {
			return 0, err
		}
	}
	return b, nil
}

// write сохраняет только форматированный draft; проверка не пишет bytes.
func (p *jsonParser) write(text string) error {
	if !p.format {
		return nil
	}
	_, err := p.output.WriteString(text)
	return err
}

// copyByte переносит исходный byte лексемы без нормализации числа или escape.
func (p *jsonParser) copyByte() (byte, error) {
	b, err := p.take()
	if err != nil {
		return 0, err
	}
	if p.format {
		err = p.output.WriteByte(b)
	}
	return b, err
}

// newline выдаёт отступ порциями, не выделяя строку размером с глубину.
func (p *jsonParser) newline(depth int) error {
	if !p.format || p.opts.Lines {
		return nil
	}
	if err := p.write("\n"); err != nil {
		return err
	}
	for i := 0; i < depth; i++ {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		if err := p.write("  "); err != nil {
			return err
		}
	}
	return nil
}

// space различает физические записи JSONL и whitespace внутри обычного JSON.
func (p *jsonParser) space() error {
	for {
		b, err := p.peek()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if b != ' ' && b != '\t' && b != '\n' && b != '\r' {
			return nil
		}
		if p.opts.Lines && (b == '\n' || b == '\r') {
			if len(p.frames) > 0 {
				return p.problem("запись JSONL пересекает строку")
			}
			if p.done {
				if err = p.write("\n"); err != nil {
					return err
				}
				p.done = false
			}
		}
		if _, err = p.take(); err != nil {
			return err
		}
	}
}

// push допускает новую ёмкость до выделения; lease живёт до конца прохода.
// Освобождение уровня не освобождает backing slice, поэтому lease учитывает high water.
func (p *jsonParser) push(kind byte, start Position) error {
	if len(p.frames) == cap(p.frames) {
		if cap(p.frames) > math.MaxInt/2 {
			return p.problem("глубина переполнена")
		}
		capacity := max(16, cap(p.frames)*2)
		if uint64(capacity) > math.MaxUint64/256 {
			return p.problem("глубина переполнена")
		}
		release, err := p.opts.Admit(p.ctx, uint64(capacity)*256)
		if err != nil {
			return err
		}
		if release == nil {
			return errors.New("структура: нет допуска уровня")
		}
		frames := make([]jsonFrame, len(p.frames), capacity)
		copy(frames, p.frames)
		if p.stackRelease != nil {
			p.stackRelease()
		}
		p.stackRelease = release
		p.frames = frames
	}
	state := uint8(0)
	if kind == '[' {
		state = 5
	}
	p.frames = append(p.frames, jsonFrame{kind: kind, state: state, start: start})
	return nil
}

// event передаёт metadata без содержимого токена; caller удерживает revision.
func (p *jsonParser) event(e JSONEvent) error {
	if p.opts.Visit != nil {
		return p.opts.Visit(e)
	}
	return nil
}

// closeContainer проверяет пару скобок и публикует полный исходный диапазон.
func (p *jsonParser) closeContainer(b byte) error {
	f := p.frames[len(p.frames)-1]
	if (f.kind == '{' && b != '}') || (f.kind == '[' && b != ']') {
		return p.problem("непарная скобка")
	}
	if f.nonempty {
		if err := p.newline(len(p.frames) - 1); err != nil {
			return err
		}
	}
	if _, err := p.copyByte(); err != nil {
		return err
	}
	p.frames = p.frames[:len(p.frames)-1]
	kind := "object"
	if f.kind == '[' {
		kind = "array"
	}
	return p.event(JSONEvent{Kind: kind, Start: f.start, End: p.pos, Depth: uint64(len(p.frames))})
}

// parse реализует итеративную грамматику, не расходуя Go stack на глубину входа.
func (p *jsonParser) parse() error {
	for {
		if err := p.space(); err != nil {
			return err
		}
		b, err := p.peek()
		if errors.Is(err, io.EOF) {
			if len(p.frames) > 0 || (!p.any && !p.opts.Lines) {
				return p.problem("ожидалось значение")
			}
			if p.opts.Lines && p.done {
				return p.write("\n")
			}
			return nil
		}
		if err != nil {
			return err
		}
		key := false
		value := false
		if len(p.frames) == 0 {
			if p.done {
				return p.problem("лишнее значение")
			}
			value = true
			p.done = true
			p.any = true
		} else {
			f := &p.frames[len(p.frames)-1]
			switch f.state {
			case 0, 1:
				if b == '}' && f.state == 0 {
					if err = p.closeContainer(b); err != nil {
						return err
					}
					continue
				}
				if b != '"' {
					return p.problem("ожидался ключ")
				}
				if !f.nonempty {
					if err = p.newline(len(p.frames)); err != nil {
						return err
					}
				}
				key = true
				f.state = 2
				f.nonempty = true
			case 2:
				if b != ':' {
					return p.problem("ожидалось двоеточие")
				}
				if _, err = p.take(); err != nil {
					return err
				}
				text := ":"
				if !p.opts.Lines {
					text = ": "
				}
				if err = p.write(text); err != nil {
					return err
				}
				f.state = 3
				continue
			case 3:
				value = true
				f.state = 4
			case 5, 6:
				if b == ']' && f.state == 5 {
					if err = p.closeContainer(b); err != nil {
						return err
					}
					continue
				}
				if !f.nonempty {
					if err = p.newline(len(p.frames)); err != nil {
						return err
					}
				}
				value = true
				f.state = 7
				f.nonempty = true
			case 4, 7:
				if b == '}' || b == ']' {
					if err = p.closeContainer(b); err != nil {
						return err
					}
					continue
				}
				if b != ',' {
					return p.problem("ожидалась запятая")
				}
				if _, err = p.copyByte(); err != nil {
					return err
				}
				if f.state == 4 {
					f.state = 1
				} else {
					f.state = 6
				}
				if err = p.newline(len(p.frames)); err != nil {
					return err
				}
				continue
			}
		}
		if !value && !key {
			return p.problem("неверное состояние")
		}
		start := p.pos
		if value && (b == '{' || b == '[') {
			if _, err = p.copyByte(); err != nil {
				return err
			}
			if err = p.push(b, start); err != nil {
				return err
			}
			continue
		}
		kind := ""
		if p.matcher != nil {
			p.matcher.reset(key)
		}
		switch {
		case b == '"':
			kind = "string"
			err = p.stringToken()
		case value && (b == '-' || (b >= '0' && b <= '9')):
			kind = "number"
			err = p.number()
		case value && b == 't':
			kind = "boolean"
			err = p.literal("true")
		case value && b == 'f':
			kind = "boolean"
			err = p.literal("false")
		case value && b == 'n':
			kind = "null"
			err = p.literal("null")
		default:
			return p.problem("ожидалось значение")
		}
		if err != nil {
			return err
		}
		matched := p.matcher != nil && p.matcher.matched
		if err = p.event(JSONEvent{Kind: kind, Key: key, Match: matched, Start: start, End: p.pos, Depth: uint64(len(p.frames))}); err != nil {
			return err
		}
	}
}
