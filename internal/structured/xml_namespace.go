package structured

import (
	"encoding/xml"
	"errors"
	"math"
	"strings"
	"unicode/utf8"
)

// xmlNamespace — фиксированный W3C namespace зарезервированного xml префикса.
const xmlNamespace = "http://www.w3.org/XML/1998/namespace"

// xmlnsNamespace — фиксированный W3C namespace деклараций xmlns, не пользовательский ресурс.
const xmlnsNamespace = "http://www.w3.org/2000/xmlns/"

// xmlNameStart реализует XML 1.0 Fifth Edition NameStartChar без двоеточия.
func xmlNameStart(r rune) bool {
	return r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= 0xc0 && r <= 0xd6 || r >= 0xd8 && r <= 0xf6 || r >= 0xf8 && r <= 0x2ff || r >= 0x370 && r <= 0x37d || r >= 0x37f && r <= 0x1fff || r >= 0x200c && r <= 0x200d || r >= 0x2070 && r <= 0x218f || r >= 0x2c00 && r <= 0x2fef || r >= 0x3001 && r <= 0xd7ff || r >= 0xf900 && r <= 0xfdcf || r >= 0xfdf0 && r <= 0xfffd || r >= 0x10000 && r <= 0xeffff
}

// xmlNCName проверяет обе части QName отдельно, включая недопустимое p:1name.
func xmlNCName(name string) bool {
	if name == "" || !utf8.ValidString(name) {
		return false
	}
	first := true
	for _, r := range name {
		if first {
			if !xmlNameStart(r) {
				return false
			}
			first = false
		} else if !xmlNameStart(r) && r != '-' && r != '.' && !(r >= '0' && r <= '9') && r != 0xb7 && !(r >= 0x300 && r <= 0x36f) && !(r >= 0x203f && r <= 0x2040) {
			return false
		}
	}
	return true
}

// xmlQName проверяет lexical prefix/local до поиска namespace URI.
func xmlQName(name xml.Name) bool {
	return xmlNCName(name.Local) && (name.Space == "" || xmlNCName(name.Space))
}

// namespace ищет ближайшее объявление, xml prefix имеет неизменный built-in URI.
func (p *xmlParser) namespace(prefix string) (string, bool) {
	if prefix == "xml" {
		return xmlNamespace, true
	}
	for i := len(p.frames) - 1; i >= 0; i-- {
		for j := len(p.frames[i].bindings) - 1; j >= 0; j-- {
			b := p.frames[i].bindings[j]
			if b.prefix == prefix {
				return b.uri, true
			}
		}
	}
	return "", prefix == ""
}

// growStack удерживает backing ёмкость до конца parser, без unaccounted high water.
func (p *xmlParser) growStack() error {
	if len(p.frames) < cap(p.frames) {
		return nil
	}
	if cap(p.frames) > math.MaxInt/2 {
		return errors.New("XML: переполнение стека")
	}
	capacity := max(16, cap(p.frames)*2)
	if uint64(capacity) > math.MaxUint64/512 {
		return errors.New("XML: переполнение допуска стека")
	}
	release, err := p.opts.Admit(p.ctx, uint64(capacity)*512)
	if err != nil {
		return err
	}
	if release == nil {
		return errors.New("XML: нет допуска стека")
	}
	frames := make([]xmlFrame, len(p.frames), capacity)
	copy(frames, p.frames)
	if p.stackRelease != nil {
		p.stackRelease()
	}
	p.stackRelease = release
	p.frames = frames
	return nil
}

// declaration распознаёт xmlns/default xmlns без применения default URI к attrs.
func declaration(attr xml.Attr) (prefix string, ok bool) {
	if attr.Name.Space == "xmlns" {
		return attr.Name.Local, true
	}
	if attr.Name.Space == "" && attr.Name.Local == "xmlns" {
		return "", true
	}
	return "", false
}

// start проверяет scope/expanded uniqueness до события и записи formatted tag.
func (p *xmlParser) start(value xml.StartElement, raw []byte, start Position) error {
	if !xmlQName(value.Name) || value.Name.Space == "xmlns" {
		return p.problem(start, "неверное QName элемента")
	}
	if len(p.frames) == 0 {
		if p.rootClosed {
			return p.problem(start, "несколько корней XML")
		}
		p.rootSeen = true
		if err := p.separator(); err != nil {
			return err
		}
	} else {
		parent := &p.frames[len(p.frames)-1]
		parent.child = true
		if p.format && parent.text {
			return p.unsafe(start)
		}
	}
	if err := p.growStack(); err != nil {
		return err
	}
	bytes := uint64(len(value.Name.Space)+len(value.Name.Local))*8 + 2048
	for _, attr := range value.Attr {
		n := uint64(len(attr.Name.Space) + len(attr.Name.Local) + len(attr.Value))
		if n > (math.MaxUint64-bytes)/16 {
			return p.problem(start, "переполнение namespace памяти")
		}
		bytes += n * 16
	}
	release, err := p.opts.Admit(p.ctx, bytes)
	if err != nil {
		return err
	}
	if release == nil {
		return errors.New("XML: нет допуска scope")
	}
	accepted := false
	defer func() {
		if !accepted {
			release()
		}
	}()
	frame := xmlFrame{name: xml.Name{Space: strings.Clone(value.Name.Space), Local: strings.Clone(value.Name.Local)}, start: start, release: release}
	declared := map[string]bool{}
	for _, attr := range value.Attr {
		prefix, ok := declaration(attr)
		if !ok {
			continue
		}
		if prefix != "" && !xmlNCName(prefix) || declared[prefix] {
			return p.problem(start, "повторное/неверное namespace объявление")
		}
		declared[prefix] = true
		if prefix == "xmlns" || attr.Value == xmlnsNamespace || (prefix == "xml" && attr.Value != xmlNamespace) || (prefix != "xml" && attr.Value == xmlNamespace) || (prefix != "" && attr.Value == "") {
			return p.problem(start, "недопустимое namespace связывание")
		}
		frame.bindings = append(frame.bindings, xmlBinding{prefix: strings.Clone(prefix), uri: strings.Clone(attr.Value)})
	}
	p.frames = append(p.frames, frame)
	accepted = true
	uri, ok := p.namespace(value.Name.Space)
	if !ok {
		return p.problem(start, "необъявленный prefix элемента")
	}
	p.frames[len(p.frames)-1].uri = uri
	attributes, err := xmlAttributes(raw)
	if err != nil {
		return p.problem(start, "неверные исходные границы атрибутов")
	}
	if len(attributes) != len(value.Attr) {
		return p.problem(start, "неверное число атрибутов")
	}
	seen := map[xml.Name]bool{}
	for index, attr := range value.Attr {
		if !xmlQName(attr.Name) {
			return p.problem(start, "неверное QName атрибута")
		}
		if _, ok := declaration(attr); ok {
			continue
		}
		uri := ""
		if attr.Name.Space != "" {
			uri, ok = p.namespace(attr.Name.Space)
			if !ok {
				return p.problem(start, "необъявленный prefix атрибута")
			}
		}
		name := xml.Name{Space: uri, Local: attr.Name.Local}
		if seen[name] {
			return p.problem(start, "повторный expanded атрибут")
		}
		seen[name] = true
		if p.format && uri == xmlNamespace && attr.Name.Local == "space" && attr.Value != "default" {
			return p.unsafe(start)
		}
		a := attributes[index]
		first, _ := advanceXMLPosition(start, p.cr, raw[:a.valueStart])
		last, _ := advanceXMLPosition(start, p.cr, raw[:a.valueEnd])
		match := p.opts.Query != nil && p.opts.Query.Attributes && strings.Contains(attr.Value, p.opts.Query.Pattern)
		if err = p.visit(XMLEvent{Kind: "attribute", Prefix: attr.Name.Space, Local: attr.Name.Local, Namespace: uri, Start: first, End: last, Depth: uint64(len(p.frames)), Match: match}); err != nil {
			return err
		}
	}
	if p.format {
		return p.formattedStart(raw, attributes)
	}
	return nil
}

// end требует совпадения lexical QName, а не только совпадения expanded URI.
func (p *xmlParser) end(value xml.EndElement, raw []byte, end Position) error {
	if len(p.frames) == 0 {
		return p.problem(p.pos, "лишняя закрывающая XML метка")
	}
	index := len(p.frames) - 1
	frame := p.frames[index]
	if frame.name != value.Name {
		return p.problem(p.pos, "закрывающая XML метка не совпадает")
	}
	if err := p.visit(XMLEvent{Kind: "element", Prefix: frame.name.Space, Local: frame.name.Local, Namespace: frame.uri, Start: frame.start, End: end, Depth: uint64(index)}); err != nil {
		return err
	}
	if err := p.write(raw); err != nil {
		return err
	}
	p.frames[index] = xmlFrame{}
	p.frames = p.frames[:index]
	frame.release()
	if index == 0 {
		p.rootClosed = true
	}
	return nil
}
