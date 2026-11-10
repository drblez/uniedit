package structured

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"strings"
	"unicode/utf8"
)

// ErrUnsafeXMLFormatting запрещает форматирование с неоднозначной семантикой.
var ErrUnsafeXMLFormatting = errors.New("XML: небезопасно менять смешанное содержимое или xml:space=preserve")

// XMLEvent описывает исходный element/attribute/text, не изменяя документ.
// Prefix/Local/Namespace разделены, Start/End — полуоткрытый UTF-8 span, Depth
// задаёт вложенность; строки заимствуются только до возврата Visit. Match относится к decoded значению выбранной роли запроса.
type XMLEvent struct {
	Kind, Prefix, Local, Namespace string
	Start, End                     Position
	Depth                          uint64
	Match                          bool
}

// XMLQuery задаёт буквальный Pattern с учётом регистра и роли Text/Attributes.
// Внешние функции, XSD, XPath и обращения к внешним ресурсам не выполняются.
type XMLQuery struct {
	Pattern          string
	Text, Attributes bool
}

// XMLOptions задаёт admission, namespace-aware события, запрос и прогресс.
// SourceEncoding — уже декодированная исходная кодировка (по умолчанию UTF-8),
// нужна для согласования XML declaration; Visit/Progress ошибки отменяют draft.
type XMLOptions struct {
	Admit          Admission
	Visit          func(XMLEvent) error
	Query          *XMLQuery
	Progress       func(Position) error
	SourceEncoding string
}

// ValidateXML проверяет полный UTF-8 input со строгими namespace правилами.
// ctx отменяет чтение; opts допускает рабочую память до аллокаций. Возвращает
// исходную позицию/ресурсную ошибку без внешнего I/O или изменения документа.
func ValidateXML(ctx context.Context, input io.Reader, opts XMLOptions) error {
	return processXML(ctx, input, io.Discard, opts, false)
}

// xmlBinding — объявление prefix/URI только текущего уровня namespace stack.
type xmlBinding struct{ prefix, uri string }

// xmlFrame хранит lexical/expanded имя элемента, scope и источник диапазона.
type xmlFrame struct {
	name        xml.Name
	uri         string
	bindings    []xmlBinding
	start       Position
	release     func()
	text, child bool
}

// xmlParser объединяет RawToken, явный namespace стек и source metadata.
type xmlParser struct {
	textQuery            *xmlTextQuery
	ctx                  context.Context
	opts                 XMLOptions
	reader               *xmlInput
	decoder              *xml.Decoder
	output               *bufio.Writer
	format               bool
	lastOutput           byte
	pos                  Position
	cr                   bool
	frames               []xmlFrame
	stackRelease         func()
	rootSeen, rootClosed bool
}

// processXML — единый разбор для валидации, запросов и консервативного formatter.
func processXML(ctx context.Context, input io.Reader, output io.Writer, opts XMLOptions, format bool) (failure error) {
	if ctx == nil || input == nil || output == nil || opts.Admit == nil {
		return errors.New("XML: неверные параметры")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	release, err := opts.Admit(ctx, 160<<10)
	if err != nil {
		return err
	}
	if release == nil {
		return errors.New("XML: нет допуска памяти")
	}
	defer release()
	if opts.Query != nil && (opts.Query.Pattern == "" || !utf8.ValidString(opts.Query.Pattern) || (!opts.Query.Text && !opts.Query.Attributes)) {
		return errors.New("XML: неверный запрос")
	}
	reader := &xmlInput{ctx: ctx, input: bufio.NewReaderSize(input, 64<<10), admit: opts.Admit}
	defer reader.close()
	reader.position = Position{Line: 1, Column: 1}
	reader.progress = opts.Progress
	p := &xmlParser{ctx: ctx, opts: opts, reader: reader, decoder: xml.NewDecoder(reader), output: bufio.NewWriterSize(output, 64<<10), format: format, pos: Position{Line: 1, Column: 1}}
	if opts.Query != nil && opts.Query.Text {
		matcher, err := newJSONMatcher(ctx, &JSONQuery{Pattern: opts.Query.Pattern, Values: true}, opts.Admit)
		if err != nil {
			return err
		}
		defer matcher.close()
		p.textQuery = &xmlTextQuery{matcher: matcher}
	}
	p.decoder.Strict = true
	p.decoder.CharsetReader = func(charset string, decoded io.Reader) (io.Reader, error) {
		if !xmlEncodingMatches(opts.SourceEncoding, charset) {
			return nil, errors.New("XML: объявление кодировки не соответствует исходному файлу")
		}
		return decoded, nil
	}
	defer func() {
		for _, f := range p.frames {
			f.release()
		}
		if p.stackRelease != nil {
			p.stackRelease()
		}
	}()
	if err = p.run(); err != nil {
		return err
	}
	if format && p.lastOutput != '\n' {
		if err = p.write([]byte("\n")); err != nil {
			return err
		}
	}
	return p.output.Flush()
}

// xmlEncodingMatches разрешает только уже декодированную caller-ом кодировку.
func xmlEncodingMatches(source, declared string) bool {
	normalize := func(value string) string {
		return strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(value))
	}
	a, b := normalize(source), normalize(declared)
	if a == "" {
		a = "utf8"
	}
	if a == b {
		return true
	}
	if b == "utf16" && (a == "utf16le" || a == "utf16be") {
		return true
	}
	return (a == "cp1251" && b == "windows1251") || (a == "cp1252" && b == "windows1252") || (a == "cp866" && b == "ibm866")
}

// problem возвращает безопасный фиксированный reason с исходной позицией.
func (p *xmlParser) problem(position Position, reason string) error {
	return &SyntaxError{Position: position, Reason: reason}
}

// unsafe запрещает Commit с отдельной распознаваемой причиной консервативного отказа.
func (p *xmlParser) unsafe(position Position) error {
	return errors.Join(p.problem(position, "небезопасный отступ для mixed content/xml:space"), ErrUnsafeXMLFormatting)
}

// write копирует только draft; никакие XML lexemes не перекодируются XML encoder-ом.
func (p *xmlParser) write(data []byte) error {
	if !p.format || len(data) == 0 {
		return nil
	}
	if _, err := p.output.Write(data); err != nil {
		return err
	}
	p.lastOutput = data[len(data)-1]
	return nil
}

// separator отделяет prolog/root/comments вне корня без изменения CharData корня.
func (p *xmlParser) separator() error {
	if p.lastOutput != 0 && p.lastOutput != '\n' {
		return p.write([]byte("\n"))
	}
	return nil
}

// visit передаёт borrowed metadata до возврата callback; содержимое не сохраняется.
func (p *xmlParser) visit(event XMLEvent) error {
	if p.opts.Visit != nil {
		return p.opts.Visit(event)
	}
	return nil
}

// xmlWhitespace отличает XML S от произвольного Unicode whitespace.
func xmlWhitespace(data []byte) bool {
	for _, b := range data {
		if b != ' ' && b != '\n' && b != '\r' && b != '\t' {
			return false
		}
	}
	return true
}

// run проверяет token stream полностью; RawToken сам не проверяет парность/namespace.
func (p *xmlParser) run() error {
	for {
		before := uint64(p.decoder.InputOffset())
		token, err := p.decoder.RawToken()
		after := uint64(p.decoder.InputOffset())
		raw, rangeError := p.reader.span(before, after)
		if rangeError != nil {
			return rangeError
		}
		start := p.pos
		end, cr := advanceXMLPosition(start, p.cr, raw)
		if err != nil {
			if p.reader.failure != nil {
				return p.reader.failure
			}
			if errors.Is(err, io.EOF) {
				if len(p.frames) != 0 || !p.rootSeen {
					return p.problem(end, "незавершённый XML документ")
				}
				return nil
			}
			return p.problem(end, "некорректная XML разметка")
		}
		if after > math.MaxInt64 {
			return p.problem(start, "переполнение координаты")
		}
		if p.opts.Progress != nil {
			if err = p.opts.Progress(end); err != nil {
				return err
			}
		}
		if p.textQuery != nil {
			if _, ok := token.(xml.CharData); !ok {
				p.textQuery.reset()
			}
		}
		switch value := token.(type) {
		case xml.StartElement:
			if err = p.start(value, raw, start); err != nil {
				return err
			}
		case xml.EndElement:
			if err = p.end(value, raw, end); err != nil {
				return err
			}
		case xml.CharData:
			if len(p.frames) == 0 {
				if !xmlWhitespace(raw) || bytes.HasPrefix(raw, []byte("<![CDATA[")) {
					return p.problem(start, "текст вне корня XML")
				}
				if p.lastOutput != 0 {
					if err = p.separator(); err != nil {
						return err
					}
				}
			} else {
				f := &p.frames[len(p.frames)-1]
				if !xmlWhitespace(value) {
					f.text = true
					if p.format && f.child {
						return p.unsafe(start)
					}
				}
				first, last := start, end
				if bytes.HasPrefix(raw, []byte("<![CDATA[")) {
					first, _ = advanceXMLPosition(start, p.cr, raw[:9])
					last, _ = advanceXMLPosition(start, p.cr, raw[:len(raw)-3])
				}
				match := false
				if p.textQuery != nil {
					first, match = p.textQuery.feed(value, first, last)
				}
				if err = p.visit(XMLEvent{Kind: "text", Start: first, End: last, Depth: uint64(len(p.frames)), Match: match}); err != nil {
					return err
				}
				if err = p.write(raw); err != nil {
					return err
				}
			}
		case xml.Comment:
			if err = p.visit(XMLEvent{Kind: "comment", Start: start, End: end, Depth: uint64(len(p.frames))}); err != nil {
				return err
			}
			if len(p.frames) == 0 {
				if err = p.separator(); err != nil {
					return err
				}
			}
			if err = p.write(raw); err != nil {
				return err
			}
		case xml.ProcInst:
			if value.Target != "xml" {
				if err = p.visit(XMLEvent{Kind: "pi", Local: value.Target, Start: start, End: end, Depth: uint64(len(p.frames))}); err != nil {
					return err
				}
			}
			if strings.EqualFold(value.Target, "xml") && (value.Target != "xml" || start.Offset != 0) {
				return p.problem(start, "XML declaration допустима только в начале")
			}
			if len(p.frames) == 0 {
				if err = p.separator(); err != nil {
					return err
				}
			}
			if err = p.write(raw); err != nil {
				return err
			}
		case xml.Directive:
			return p.problem(start, "DTD и внешние сущности запрещены")
		default:
			return p.problem(start, "неподдерживаемая XML разметка")
		}
		p.pos, p.cr = end, cr
		p.reader.consume(after)
	}
}
