package command

import (
	"context"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// token хранит immutable literal и позицию в исходной строке, без side effects.
type token struct {
	value  string
	offset uint64
	quoted bool
}

// Parse разбирает весь text после admission, не выполняя действий. ctx отменяет
// подготовку; admit допускает peak owned tokens и возвращает release. Результат —
// проверенная Command либо zero/ошибка с безопасной byte позицией без текста.
func Parse(ctx context.Context, text string, admit Admission) (Command, error) {
	syntax := func(at uint64) (Command, error) { return Command{}, &SyntaxError{Offset: at} }
	if ctx == nil || admit == nil {
		return syntax(0)
	}
	if err := ctx.Err(); err != nil {
		return Command{}, err
	}
	if uint64(len(text)) > (math.MaxUint64-4096)/4 {
		return syntax(0)
	}
	release, err := admit(ctx, uint64(len(text))*4+4096)
	if err != nil {
		return Command{}, err
	}
	if release == nil {
		return syntax(0)
	}
	defer release()
	if !utf8.ValidString(text) {
		return syntax(0)
	}
	tokens, err := lex(ctx, text)
	if err != nil {
		return Command{}, err
	}
	if len(tokens) == 0 || tokens[0].quoted {
		return syntax(0)
	}
	name := keyword(tokens[0].value)
	switch name {
	case "F":
		name = string(Find)
	case "C":
		name = string(Change)
	case "X":
		name = string(Exclude)
	case "L":
		name = string(Locate)
	}
	result := Command{Kind: Kind(name)}
	literal := func(index int) (string, bool) {
		if index >= len(tokens) || !tokens[index].quoted {
			return "", false
		}
		return tokens[index].value, true
	}
	number := func(index int) (uint64, error) {
		if index >= len(tokens) || tokens[index].quoted {
			return 0, &SyntaxError{Offset: uint64(len(text))}
		}
		t := tokens[index]
		if t.value == "" {
			return 0, &SyntaxError{Offset: t.offset}
		}
		value := uint64(0)
		for i := 0; i < len(t.value); i++ {
			if i%4096 == 0 {
				if e := ctx.Err(); e != nil {
					return 0, e
				}
			}
			c := t.value[i]
			if c < '0' || c > '9' || value > (math.MaxUint64-uint64(c-'0'))/10 {
				return 0, &SyntaxError{Offset: t.offset + uint64(i)}
			}
			value = value*10 + uint64(c-'0')
		}
		return value, nil
	}
	switch result.Kind {
	case Find, Only, Exclude:
		if len(tokens) != 2 {
			return syntax(uint64(len(text)))
		}
		var ok bool
		result.Pattern, ok = literal(1)
		if !ok {
			return syntax(tokens[1].offset)
		}
	case Change:
		if len(tokens) != 3 && len(tokens) != 4 {
			return syntax(uint64(len(text)))
		}
		var ok bool
		result.Pattern, ok = literal(1)
		if !ok {
			return syntax(tokens[1].offset)
		}
		result.Replacement, ok = literal(2)
		if !ok {
			return syntax(tokens[2].offset)
		}
		if len(tokens) == 4 {
			if tokens[3].quoted || keyword(tokens[3].value) != "ALL" {
				return syntax(tokens[3].offset)
			}
			result.All = true
		}
	case Locate, Context:
		if len(tokens) != 2 {
			return syntax(uint64(len(text)))
		}
		result.Number, err = number(1)
		if err != nil {
			return Command{}, err
		}
	case Columns:
		if len(tokens) > 2 {
			return syntax(tokens[2].offset)
		}
		if len(tokens) == 2 {
			if tokens[1].quoted {
				return syntax(tokens[1].offset)
			}
			switch keyword(tokens[1].value) {
			case "ON":
				result.Columns = ColumnsOn
			case "OFF":
				result.Columns = ColumnsOff
			default:
				return syntax(tokens[1].offset)
			}
		}
	default:
		if name != "RESET" || len(tokens) != 2 || tokens[1].quoted || keyword(tokens[1].value) != "EXCLUDED" {
			return syntax(tokens[0].offset)
		}
		result.Kind = ResetExcluded
	}
	if result.Validate() != nil {
		return syntax(tokens[len(tokens)-1].offset)
	}
	return result, nil
}

// keyword приводит только короткое ASCII имя: Unicode confusables и длинные
// аргументы не становятся командой и не требуют большого uppercase allocation.
func keyword(text string) string {
	if len(text) == 0 || len(text) > 8 {
		return ""
	}
	var name [8]byte
	for i := range text {
		c := text[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c < 'A' || c > 'Z' {
			return ""
		}
		name[i] = c
	}
	return string(name[:len(text)])
}

// lex проверяет весь ввод до dispatch; токенов грамматики не более четырёх,
// а длина их literal содержимого ограничивается только admission/uint64.
func lex(ctx context.Context, text string) ([]token, error) {
	result := make([]token, 0, 4)
	space := func(at int) (bool, int) { r, n := utf8.DecodeRuneInString(text[at:]); return unicode.IsSpace(r), n }
	for at := 0; at < len(text); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		blank, n := space(at)
		if blank {
			at += n
			continue
		}
		if len(result) == 4 {
			return nil, &SyntaxError{Offset: uint64(at)}
		}
		start := at
		if text[at] != '"' {
			for at < len(text) {
				if at%4096 == 0 {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
				}
				blank, n = space(at)
				if blank {
					break
				}
				if text[at] == '"' {
					return nil, &SyntaxError{Offset: uint64(at)}
				}
				at += n
			}
			result = append(result, token{value: text[start:at], offset: uint64(start)})
			continue
		}
		at++
		piece := at
		var builder strings.Builder
		escaped := false
		closed := false
		for at < len(text) {
			if at%4096 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			if text[at] == '"' {
				value := text[piece:at]
				if escaped {
					builder.WriteString(value)
					value = builder.String()
				}
				at++
				if at < len(text) {
					blank, _ = space(at)
					if !blank {
						return nil, &SyntaxError{Offset: uint64(at)}
					}
				}
				result = append(result, token{value: value, offset: uint64(start), quoted: true})
				closed = true
				break
			}
			if text[at] == '\\' {
				if at+1 >= len(text) || text[at+1] != '\\' && text[at+1] != '"' {
					return nil, &SyntaxError{Offset: uint64(at)}
				}
				escaped = true
				builder.WriteString(text[piece:at])
				builder.WriteByte(text[at+1])
				at += 2
				piece = at
				continue
			}
			// UTF-8 проверен до lex; шаг по byte сохраняет точную позицию ошибки.
			at++
		}
		if !closed {
			return nil, &SyntaxError{Offset: uint64(start)}
		}
	}
	return result, nil
}
