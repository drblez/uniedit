package structured

import (
	"context"
	"io"
)

// FormatXML пишет консервативный UTF-8 draft в output: значимое содержимое и
// лексемы сохраняются, нормализуются лишь разделители атрибутов/whitespace вне
// корня. ctx/opts управляют отменой/admission. Ошибка требует отбросить весь draft;
// mixed content/xml:space=preserve отклоняются, внешние ресурсы запрещены.
func FormatXML(ctx context.Context, input io.Reader, output io.Writer, opts XMLOptions) error {
	return processXML(ctx, input, output, opts, true)
}

// xmlAttributeSpan адресует исходные name/value bytes, сохраняя quote/escapes.
type xmlAttributeSpan struct {
	nameStart, nameEnd, valueStart, valueEnd int
	quote                                    byte
}

// xmlSpaceByte проверяет только ASCII XML S между частями start tag.
func xmlSpaceByte(b byte) bool { return b == ' ' || b == '\t' || b == '\r' || b == '\n' }

// xmlAttributes разбирает уже подтверждённую RawToken start tag без второго DOM.
func xmlAttributes(raw []byte) ([]xmlAttributeSpan, error) {
	if len(raw) < 3 || raw[0] != '<' {
		return nil, io.ErrUnexpectedEOF
	}
	i := 1
	for i < len(raw) && !xmlSpaceByte(raw[i]) && raw[i] != '/' && raw[i] != '>' {
		i++
	}
	var spans []xmlAttributeSpan
	for {
		for i < len(raw) && xmlSpaceByte(raw[i]) {
			i++
		}
		if i >= len(raw) {
			return nil, io.ErrUnexpectedEOF
		}
		if raw[i] == '/' || raw[i] == '>' {
			return spans, nil
		}
		a := xmlAttributeSpan{nameStart: i}
		for i < len(raw) && !xmlSpaceByte(raw[i]) && raw[i] != '=' {
			i++
		}
		a.nameEnd = i
		for i < len(raw) && xmlSpaceByte(raw[i]) {
			i++
		}
		if i >= len(raw) || raw[i] != '=' {
			return nil, io.ErrUnexpectedEOF
		}
		i++
		for i < len(raw) && xmlSpaceByte(raw[i]) {
			i++
		}
		if i >= len(raw) || (raw[i] != '"' && raw[i] != '\'') {
			return nil, io.ErrUnexpectedEOF
		}
		a.quote = raw[i]
		i++
		a.valueStart = i
		for i < len(raw) && raw[i] != a.quote {
			i++
		}
		if i >= len(raw) {
			return nil, io.ErrUnexpectedEOF
		}
		a.valueEnd = i
		i++
		spans = append(spans, a)
	}
}

// formattedStart меняет лишь separators вне quoted values, не добавляет CharData.
func (p *xmlParser) formattedStart(raw []byte, attrs []xmlAttributeSpan) error {
	end := 1
	for end < len(raw) && !xmlSpaceByte(raw[end]) && raw[end] != '/' && raw[end] != '>' {
		end++
	}
	if err := p.write(raw[:end]); err != nil {
		return err
	}
	for _, a := range attrs {
		if err := p.write([]byte(" ")); err != nil {
			return err
		}
		if err := p.write(raw[a.nameStart:a.nameEnd]); err != nil {
			return err
		}
		if err := p.write([]byte{'=', a.quote}); err != nil {
			return err
		}
		if err := p.write(raw[a.valueStart:a.valueEnd]); err != nil {
			return err
		}
		if err := p.write([]byte{a.quote}); err != nil {
			return err
		}
	}
	if len(raw) >= 2 && raw[len(raw)-2] == '/' {
		return p.write([]byte("/>"))
	}
	return p.write([]byte(">"))
}
