package structured

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/antchfx/xpath"
)

// ErrXPath не раскрывает пользовательское выражение, namespace или XML в error.
var ErrXPath = errors.New("неверный XPath 1.0 или неподдерживаемая функция")

// XPathRequest содержит локальное выражение и явные prefix→URI mappings.
// Внешние/user функции отсутствуют, SourceEncoding согласует XML declaration.
type XPathRequest struct {
	Expression     string            `json:"expression"`
	Namespaces     map[string]string `json:"namespaces"`
	SourceEncoding string            `json:"source_encoding,omitempty"`
}

// XPathHit относится к UTF-8 snapshot данного запроса, не экранной проекции.
type XPathHit struct {
	// Start/End — исходный полуоткрытый byte span; Kind element/attribute/text/comment/document.
	Start, End uint64
	Kind       string
}

// XPathSummary содержит тип, полный счётчик nodes и scalar для scalar выражения.
// Поток hits считается подтверждённым только при успешном возврате RunXPath.
type XPathSummary struct {
	Kind   string
	Count  uint64
	Scalar string
}

// xpathFunctions — закрытый набор XPath 1.0, без extensions antchfx XPath 2.x.
var xpathFunctions = map[string]bool{"last": true, "position": true, "count": true, "local-name": true, "namespace-uri": true, "name": true, "string": true, "concat": true, "starts-with": true, "contains": true, "substring-before": true, "substring-after": true, "substring": true, "string-length": true, "normalize-space": true, "translate": true, "boolean": true, "not": true, "true": true, "false": true, "number": true, "sum": true, "floor": true, "ceiling": true, "round": true, "node": true, "text": true, "comment": true}

// checkXPathFunctions отделяет literals от function tokens; namespace functions,
// переменные и не входящие в XPath 1.0 extensions отклоняются до CompileWithNS.
func checkXPathFunctions(ctx context.Context, text string) error {
	if text == "" || !utf8.ValidString(text) {
		return ErrXPath
	}
	for i := 0; i < len(text); {
		if err := ctx.Err(); err != nil {
			return err
		}
		if text[i] == '\'' || text[i] == '"' {
			quote := text[i]
			i++
			for i < len(text) && text[i] != quote {
				i++
			}
			if i == len(text) {
				return ErrXPath
			}
			i++
			continue
		}
		if text[i] == '$' {
			return ErrXPath
		}
		r, n := utf8.DecodeRuneInString(text[i:])
		if !unicode.IsLetter(r) && r != '_' {
			i += n
			continue
		}
		start := i
		i += n
		for i < len(text) {
			r, n = utf8.DecodeRuneInString(text[i:])
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' && r != '.' && r != ':' {
				break
			}
			i += n
		}
		name := text[start:i]
		next := i
		for next < len(text) && (text[next] == ' ' || text[next] == '\t' || text[next] == '\r' || text[next] == '\n') {
			next++
		}
		if next < len(text) && text[next] == '(' {
			if axis := strings.LastIndex(name, "::"); axis >= 0 {
				name = name[axis+2:]
			}
			if !xpathFunctions[name] {
				return ErrXPath
			}
		}
	}
	return nil
}

// xpathNode — временный worker-only navigator node, никогда не передаётся Qt.
// Parent/siblings — O(1) cursor; optional XPath требует admission всего peak.
type xpathNode struct {
	kind                                xpath.NodeType
	name, prefix, uri, value            string
	start, end                          uint64
	parent, first, last, next, previous *xpathNode
	attrs                               []*xpathNode
}

// xpathFrame хранит lexical namespace bindings только данного уровня.
type xpathFrame struct {
	node     *xpathNode
	bindings []xmlBinding
}

// xpathAbort прерывает callback-only NodeNavigator при cancel/ресурсном отказе.
type xpathAbort struct{ err error }

// xpathState владеет всеми transient navigator allocations одного вызова.
// reserve удерживает кредит до завершения, включая Copy/Value engine temporaries.
type xpathState struct {
	ctx      context.Context
	admit    Admission
	releases []func()
	root     *xpathNode
}

// guard прерывает синхронный navigator приватным xpathAbort после Cancel;
// RunXPath ловит его на границе engine, не раскрывая пользовательскую query.
func (s *xpathState) guard() {
	if err := s.ctx.Err(); err != nil {
		panic(xpathAbort{err})
	}
}

// reserve подтверждает bytes до node/string аллокации, удерживая все releases
// до close; отказ unwinds engine через закрытый xpathAbort вместо частичного успеха.
func (s *xpathState) reserve(bytes uint64) {
	s.guard()
	release, err := s.admit(s.ctx, bytes)
	if err != nil {
		panic(xpathAbort{err})
	}
	if release == nil {
		panic(xpathAbort{ErrTreeResource})
	}
	s.releases = append(s.releases, release)
}

// close снимает допуски в обратном порядке после завершения/ошибки engine.
func (s *xpathState) close() {
	for i := len(s.releases) - 1; i >= 0; i-- {
		s.releases[i]()
	}
	s.releases = nil
}

// appendXPathChild связывает только worker-owned nodes в исходном порядке.
func appendXPathChild(parent, node *xpathNode) {
	node.parent = parent
	node.previous = parent.last
	if parent.last != nil {
		parent.last.next = node
	} else {
		parent.first = node
	}
	parent.last = node
}

// buildXPathInput строит transient cursor graph только после whole-peak admission.
// RawToken сохраняет lexical prefix; namespace URI разрешается отдельным scope.
func buildXPathInput(s *xpathState, input []byte) error {
	root := &xpathNode{kind: xpath.RootNode, end: uint64(len(input))}
	s.root = root
	decoder := xml.NewDecoder(bytes.NewReader(input))
	decoder.Strict = true
	// ValidateXML уже подтвердил соответствие declaration исходному codec.
	// Здесь input заведомо UTF-8; дополнительного transcoder/external resolver нет.
	decoder.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	frames := []xpathFrame{{node: root}}
	namespace := func(prefix string) string {
		if prefix == "xml" {
			return xmlNamespace
		}
		for i := len(frames) - 1; i >= 0; i-- {
			for j := len(frames[i].bindings) - 1; j >= 0; j-- {
				b := frames[i].bindings[j]
				if b.prefix == prefix {
					return b.uri
				}
			}
		}
		return ""
	}
	var pendingText *xpathNode
	var text strings.Builder
	flushText := func() {
		if pendingText != nil {
			pendingText.value = text.String()
			text.Reset()
			pendingText = nil
		}
	}
	for {
		s.guard()
		before := uint64(decoder.InputOffset())
		token, err := decoder.RawToken()
		after := uint64(decoder.InputOffset())
		if err == io.EOF {
			flushText()
			return nil
		}
		if err != nil {
			return ErrXPath
		}
		parent := frames[len(frames)-1].node
		if _, isText := token.(xml.CharData); !isText {
			flushText()
		}
		switch value := token.(type) {
		case xml.StartElement:
			node := &xpathNode{kind: xpath.ElementNode, name: value.Name.Local, prefix: value.Name.Space, start: before, end: after}
			frame := xpathFrame{node: node}
			for _, attr := range value.Attr {
				if prefix, ok := declaration(attr); ok {
					frame.bindings = append(frame.bindings, xmlBinding{prefix, attr.Value})
				}
			}
			frames = append(frames, frame)
			node.uri = namespace(node.prefix)
			attrs, err := xmlAttributes(input[before:after])
			if err != nil {
				return ErrXPath
			}
			for i, attr := range value.Attr {
				if _, ok := declaration(attr); ok {
					continue
				}
				uri := ""
				if attr.Name.Space != "" {
					uri = namespace(attr.Name.Space)
				}
				a := attrs[i]
				node.attrs = append(node.attrs, &xpathNode{kind: xpath.AttributeNode, name: attr.Name.Local, prefix: attr.Name.Space, uri: uri, value: attr.Value, start: before + uint64(a.valueStart), end: before + uint64(a.valueEnd), parent: node})
			}
			appendXPathChild(parent, node)
		case xml.EndElement:
			if len(frames) < 2 {
				return ErrXPath
			}
			frames[len(frames)-1].node.end = after
			frames = frames[:len(frames)-1]
		case xml.CharData:
			if parent == root && xmlWhitespace(value) {
				continue
			}
			start, end := before, after
			if bytes.HasPrefix(input[before:after], []byte("<![CDATA[")) {
				start += 9
				end -= 3
			}
			if pendingText == nil {
				pendingText = &xpathNode{kind: xpath.TextNode, start: start, end: end}
				appendXPathChild(parent, pendingText)
			}
			// Adjacent CharData/CDATA — один text node. Builder исключает O(n²)
			// копии при длинном тексте, разрезанном decoder на множество tokens.
			text.Write(value)
			pendingText.end = end

		case xml.Comment:
			appendXPathChild(parent, &xpathNode{kind: xpath.CommentNode, value: string(value), start: before, end: after})
		case xml.Directive:
			return ErrXPath
		}
	}
}

// xpathNavigator содержит только cursor; Copy не копирует transient graph.
type xpathNavigator struct {
	state     *xpathState
	node      *xpathNode
	attribute int
}

// NodeType возвращает текущий XPath kind без преобразования в UI enum.
func (n *xpathNavigator) NodeType() xpath.NodeType {
	n.state.guard()
	if n.attribute >= 0 {
		return xpath.AttributeNode
	}
	return n.node.kind
}

// current возвращает element либо выделенный attribute того же owner.
func (n *xpathNavigator) current() *xpathNode {
	n.state.guard()
	if n.attribute >= 0 {
		return n.node.attrs[n.attribute]
	}
	return n.node
}

// LocalName возвращает local name текущего элемента/атрибута.
func (n *xpathNavigator) LocalName() string { return n.current().name }

// Prefix возвращает исходный lexical prefix текущего элемента/атрибута.
func (n *xpathNavigator) Prefix() string { return n.current().prefix }

// NamespaceURL предоставляет расширение antchfx для сопоставления expanded URI.
func (n *xpathNavigator) NamespaceURL() string { return n.current().uri }

// Value возвращает XPath string-value; все дополнительные копии проходят admission.
func (n *xpathNavigator) Value() string {
	node := n.current()
	if node.kind != xpath.RootNode && node.kind != xpath.ElementNode {
		return node.value
	}
	var total uint64
	walk := func(emit func(string)) {
		for child := node.first; child != nil; {
			n.state.guard()
			if child.kind == xpath.TextNode {
				emit(child.value)
			}
			if child.first != nil {
				child = child.first
				continue
			}
			for child != nil && child != node && child.next == nil {
				child = child.parent
			}
			if child == nil || child == node {
				break
			}
			child = child.next
		}
	}
	walk(func(value string) {
		if uint64(len(value)) > math.MaxUint64-total {
			panic(xpathAbort{ErrTreeResource})
		}
		total += uint64(len(value))
	})
	if total > (math.MaxUint64-4096)/4 || total > uint64(math.MaxInt) {
		panic(xpathAbort{ErrTreeResource})
	}
	n.state.reserve(total*4 + 4096)
	var out strings.Builder
	out.Grow(int(total))
	walk(func(value string) { out.WriteString(value) })
	return out.String()
}

// Copy возвращает независимый cursor, сохраняя общий immutable worker graph.
func (n *xpathNavigator) Copy() xpath.NodeNavigator {
	n.state.reserve(256)
	return &xpathNavigator{state: n.state, node: n.node, attribute: n.attribute}
}

// MoveToRoot устанавливает virtual document root.
func (n *xpathNavigator) MoveToRoot() { n.state.guard(); n.node = n.state.root; n.attribute = -1 }

// MoveToParent возвращает true после перехода к parent либо owner attribute.
func (n *xpathNavigator) MoveToParent() bool {
	n.state.guard()
	if n.attribute >= 0 {
		n.attribute = -1
		return true
	}
	if n.node.parent == nil {
		return false
	}
	n.node = n.node.parent
	return true
}

// MoveToNextAttribute перечисляет только явные attributes, не xmlns declarations.
func (n *xpathNavigator) MoveToNextAttribute() bool {
	n.state.guard()
	if n.attribute+1 >= len(n.node.attrs) {
		return false
	}
	n.attribute++
	return true
}

// MoveToChild переходит к первому child node; attribute не имеет детей.
func (n *xpathNavigator) MoveToChild() bool {
	n.state.guard()
	if n.attribute >= 0 || n.node.first == nil {
		return false
	}
	n.node = n.node.first
	return true
}

// MoveToFirst переходит к первому sibling и возвращает факт изменения позиции.
func (n *xpathNavigator) MoveToFirst() bool {
	n.state.guard()
	if n.attribute >= 0 || n.node.previous == nil {
		return false
	}
	for n.node.previous != nil {
		n.node = n.node.previous
	}
	return true
}

// MoveToNext возвращает true при существующем следующем sibling.
func (n *xpathNavigator) MoveToNext() bool {
	n.state.guard()
	if n.attribute >= 0 || n.node.next == nil {
		return false
	}
	n.node = n.node.next
	return true
}

// MoveToPrevious возвращает true при существующем предыдущем sibling.
func (n *xpathNavigator) MoveToPrevious() bool {
	n.state.guard()
	if n.attribute >= 0 || n.node.previous == nil {
		return false
	}
	n.node = n.node.previous
	return true
}

// MoveTo копирует позицию только navigator того же immutable input graph.
func (n *xpathNavigator) MoveTo(other xpath.NodeNavigator) bool {
	n.state.guard()
	node, ok := other.(*xpathNavigator)
	if !ok || node.state != n.state {
		return false
	}
	n.node = node.node
	n.attribute = node.attribute
	return true
}

// RunXPath выполняется production-кодом только внутри ограниченного worker и
// ComputeGate. ctx отменяет traversal, input — admitted UTF-8 snapshot, request —
// expression/namespace, admit — реальный aggregate credit, emit — bounded stream.
// Возвращает summary либо фиксированную ошибку; любой failure отменяет все hits.
// Временный worker-only graph имеет ресурсную оценку, не ограничение размера входа;
// открытие/правки/ленивое дерево не зависят от допуска этого необязательного запроса.
func RunXPath(ctx context.Context, input []byte, request XPathRequest, admit Admission, emit func(XPathHit) error) (summary XPathSummary, failure error) {
	return RunXPathWithCompute(ctx, input, request, admit, func(_ context.Context, run func() error) error { return run() }, emit)
}

// RunXPathWithCompute разбивает вычисление на Compile, parse/evaluate и порции
// до 128 MoveNext. compute — обязательный watchdog production worker; emit идёт
// между compute permits, поэтому controlled disk I/O не вложен в ComputeGate.
// Остальные параметры/результаты имеют контракт RunXPath, общего cutoff выдачи нет.
func RunXPathWithCompute(ctx context.Context, input []byte, request XPathRequest, admit Admission, compute func(context.Context, func() error) error, emit func(XPathHit) error) (summary XPathSummary, failure error) {
	if ctx == nil || admit == nil || emit == nil || compute == nil {
		return summary, ErrXPath
	}
	state := &xpathState{ctx: ctx, admit: admit}
	defer func() {
		state.close()
		if problem := recover(); problem != nil {
			if abort, ok := problem.(xpathAbort); ok {
				failure = abort.err
			} else {
				failure = ErrXPath
			}
		}
	}()
	if err := checkXPathFunctions(ctx, request.Expression); err != nil {
		return summary, err
	}
	for prefix, uri := range request.Namespaces {
		if prefix == "" || !xmlNCName(prefix) || !utf8.ValidString(uri) || strings.ContainsRune(uri, 0) || (prefix == "xml" && uri != xmlNamespace) {
			return summary, ErrXPath
		}
	}
	if uint64(len(input)) > (math.MaxUint64-(1<<20))/512 || uint64(len(request.Expression)) > (math.MaxUint64-(1<<20)-uint64(len(input))*512)/512 {
		return summary, ErrTreeResource
	}
	state.reserve(uint64(len(input))*512 + uint64(len(request.Expression))*512 + 1<<20)
	// Ненулевая карта запрещает fallback библиотеки к lexical prefix при
	// отсутствии пользовательского mapping; xml имеет стандартное связывание.
	namespaces := make(map[string]string, len(request.Namespaces)+1)
	for prefix, uri := range request.Namespaces {
		namespaces[prefix] = uri
	}
	namespaces["xml"] = xmlNamespace
	var expression *xpath.Expr
	err := compute(ctx, func() error {
		var e error
		expression, e = xpath.CompileWithNS(request.Expression, namespaces)
		if e != nil {
			return ErrXPath
		}
		return nil
	})
	if err != nil {
		return summary, err
	}
	err = compute(ctx, func() error {
		if err := ValidateXML(ctx, bytes.NewReader(input), XMLOptions{Admit: admit, SourceEncoding: request.SourceEncoding}); err != nil {
			return err
		}
		return buildXPathInput(state, input)
	})
	if err != nil {
		return summary, err
	}
	navigator := &xpathNavigator{state: state, node: state.root, attribute: -1}
	var value any
	if err = compute(ctx, func() error { value = expression.Evaluate(navigator); return nil }); err != nil {
		return summary, err
	}
	switch value := value.(type) {
	case *xpath.NodeIterator:
		summary.Kind = "nodes"
		done := false
		for !done {
			batch := make([]XPathHit, 0, 128)
			err = compute(ctx, func() error {
				for range 128 {
					state.guard()
					if !value.MoveNext() {
						done = true
						break
					}
					node := value.Current().(*xpathNavigator).current()
					kind := "element"
					switch node.kind {
					case xpath.RootNode:
						kind = "document"
					case xpath.AttributeNode:
						kind = "attribute"
					case xpath.TextNode:
						kind = "text"
					case xpath.CommentNode:
						kind = "comment"
					}
					batch = append(batch, XPathHit{Start: node.start, End: node.end, Kind: kind})
				}
				return nil
			})
			if err != nil {
				return summary, err
			}
			for _, hit := range batch {
				if err = emit(hit); err != nil {
					return summary, err
				}
				if summary.Count == math.MaxUint64 {
					return summary, ErrTreeResource
				}
				summary.Count++
			}
		}

	case float64:
		summary.Kind = "number"
		summary.Scalar = strconv.FormatFloat(value, 'g', -1, 64)
	case bool:
		summary.Kind = "boolean"
		summary.Scalar = strconv.FormatBool(value)
	case string:
		summary.Kind = "string"
		summary.Scalar = value
	default:
		return summary, ErrXPath
	}
	return summary, nil
}
