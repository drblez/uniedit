package structured

import (
	"errors"
	"io"
	"unicode/utf16"
	"unicode/utf8"
)

// digit проверяет ASCII цифру грамматики JSON.
func digit(b byte) bool { return b >= '0' && b <= '9' }

// matchedRune подаёт декодированное значение в потоковый matcher.
func (p *jsonParser) matchedRune(r rune) {
	if p.matcher != nil {
		p.matcher.feedRune(r)
	}
}

// literal проверяет точное имя, не принимая расширений JavaScript.
func (p *jsonParser) literal(text string) error {
	for i := range len(text) {
		b, err := p.peek()
		if err != nil || b != text[i] {
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			return p.problem("неверный литерал")
		}
		if _, err = p.copyByte(); err != nil {
			return err
		}
		p.matchedRune(rune(b))
	}
	return nil
}

// number копирует исходную числовую лексему, не создавая float/большое число.
func (p *jsonParser) number() error {
	consume := func() error {
		b, err := p.copyByte()
		if err == nil {
			p.matchedRune(rune(b))
		}
		return err
	}
	b, err := p.peek()
	if err != nil {
		return err
	}
	if b == '-' {
		if err = consume(); err != nil {
			return err
		}
		b, err = p.peek()
		if err != nil {
			return p.requiredError(err, "ожидалась цифра")
		}
	}
	if !digit(b) {
		return p.requiredError(err, "ожидалась цифра")
	}
	if b == '0' {
		if err = consume(); err != nil {
			return err
		}
	} else {
		for {
			b, err = p.peek()
			if errors.Is(err, io.EOF) || err == nil && !digit(b) {
				break
			}
			if err != nil {
				return err
			}
			if err = consume(); err != nil {
				return err
			}
		}
	}
	b, err = p.peek()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if err == nil && b == '.' {
		if err = consume(); err != nil {
			return err
		}
		b, err = p.peek()
		if err != nil || !digit(b) {
			return p.requiredError(err, "ожидалась дробная цифра")
		}
		for {
			b, err = p.peek()
			if errors.Is(err, io.EOF) || err == nil && !digit(b) {
				break
			}
			if err != nil {
				return err
			}
			if err = consume(); err != nil {
				return err
			}
		}
	}
	b, err = p.peek()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if err == nil && (b == 'e' || b == 'E') {
		if err = consume(); err != nil {
			return err
		}
		b, err = p.peek()
		if err == nil && (b == '+' || b == '-') {
			if err = consume(); err != nil {
				return err
			}
			b, err = p.peek()
		}
		if err != nil || !digit(b) {
			return p.requiredError(err, "ожидалась цифра экспоненты")
		}
		for {
			b, err = p.peek()
			if errors.Is(err, io.EOF) || err == nil && !digit(b) {
				break
			}
			if err != nil {
				return err
			}
			if err = consume(); err != nil {
				return err
			}
		}
	}
	return nil
}

// hexUnit читает ровно четыре ASCII hex, сохраняя исходное escape написание.
func (p *jsonParser) hexUnit() (rune, error) {
	var r rune
	for range 4 {
		b, err := p.peek()
		if err != nil {
			return 0, p.requiredError(err, "незавершённый Unicode escape")
		}
		var v byte
		switch {
		case b >= '0' && b <= '9':
			v = b - '0'
		case b >= 'a' && b <= 'f':
			v = b - 'a' + 10
		case b >= 'A' && b <= 'F':
			v = b - 'A' + 10
		default:
			return 0, p.problem("неверный Unicode escape")
		}
		if _, err = p.copyByte(); err != nil {
			return 0, err
		}
		r = r*16 + rune(v)
	}
	return r, nil
}

// stringToken проверяет UTF-8/escapes порциями до одной rune, не копирует токен.
// Одинокие escaped surrogates допустимы грамматикой JSON и сохраняются побайтно;
// только текстовый matcher использует U+FFFD, как стандартный JSON decoder.
func (p *jsonParser) stringToken() error {
	if _, err := p.copyByte(); err != nil {
		return err
	}
	var high rune
	emit := func(r rune) {
		if high != 0 {
			if r >= 0xdc00 && r <= 0xdfff {
				p.matchedRune(utf16.DecodeRune(high, r))
				high = 0
				return
			}
			p.matchedRune(utf8.RuneError)
			high = 0
		}
		if r >= 0xd800 && r <= 0xdbff {
			high = r
		} else if r >= 0xdc00 && r <= 0xdfff {
			p.matchedRune(utf8.RuneError)
		} else {
			p.matchedRune(r)
		}
	}
	for {
		b, err := p.peek()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return p.problem("незавершённая строка")
			}
			return err
		}
		if b == '"' {
			if high != 0 {
				p.matchedRune(utf8.RuneError)
			}
			_, err = p.copyByte()
			return err
		}
		if b < 0x20 {
			return p.problem("управляющий символ в строке")
		}
		if b == '\\' {
			if _, err = p.copyByte(); err != nil {
				return err
			}
			b, err = p.peek()
			if err != nil {
				return p.requiredError(err, "незавершённый escape")
			}
			var r rune
			switch b {
			case '"', '\\', '/':
				r = rune(b)
			case 'b':
				r = '\b'
			case 'f':
				r = '\f'
			case 'n':
				r = '\n'
			case 'r':
				r = '\r'
			case 't':
				r = '\t'
			case 'u':
			default:
				return p.problem("неверный escape")
			}
			if _, err = p.copyByte(); err != nil {
				return err
			}
			if b == 'u' {
				r, err = p.hexUnit()
				if err != nil {
					return err
				}
			}
			emit(r)
			continue
		}
		if b < 0x80 {
			if _, err = p.copyByte(); err != nil {
				return err
			}
			emit(rune(b))
			continue
		}
		// Peek до четырёх bytes проверяет скаляр до копирования даже на границе буфера.
		size := 0
		switch {
		case b >= 0xc2 && b <= 0xdf:
			size = 2
		case b >= 0xe0 && b <= 0xef:
			size = 3
		case b >= 0xf0 && b <= 0xf4:
			size = 4
		default:
			return p.problem("неверный UTF-8")
		}
		raw, err := p.input.Peek(size)
		if err != nil || !utf8.Valid(raw) {
			return p.requiredError(err, "неверный UTF-8")
		}
		r, _ := utf8.DecodeRune(raw)
		for range size {
			if _, err = p.copyByte(); err != nil {
				return err
			}
		}
		emit(r)
	}
}

// requiredError отличает незавершённую грамматику от отмены/ошибки reader.
func (p *jsonParser) requiredError(err error, reason string) error {
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return p.problem(reason)
}
