package structured

import (
	"context"
	"encoding/json"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// pathSegment кодирует однозначный компонент, не исполняемый XPath/JSONPath.
// JSON #n — occurrence данного ключа с единицы, array index — с нуля.
// XML Q{percent-encoded URI}local[n] не зависит от исходного prefix.
func pathSegment(parentKind string, n StructureNode, format string) string {
	if format == "json" {
		if parentKind == "array" {
			return "[" + strconv.FormatUint(n.Ordinal, 10) + "]"
		}
		key, _ := json.Marshal(n.Name)
		return "[" + string(key) + "]#" + strconv.FormatUint(n.Duplicate, 10)
	}
	name := "Q{" + url.QueryEscape(n.Namespace) + "}" + n.Name
	switch n.Kind {
	case "attribute":
		name = "@" + name
	case "text":
		name = "text()"
	case "comment":
		name = "comment()"
	case "pi":
		name = "processing-instruction()"
	}
	return "/" + name + "[" + strconv.FormatUint(n.Duplicate, 10) + "]"
}

// Path возвращает полный owned однозначный путь и обязательный release памяти.
// ctx ограничивает чтение цепочки родителей; id относится к текущему disk cache.
// JSON использует [$quoted-key]#duplicate, XML — expanded Q{escaped-URI} names.
// Не является выражением для автоматического исполнения внешним инструментом.
func (t *Tree) Path(ctx context.Context, id uint64) (string, func(), error) {
	var size, count uint64
	current := id
	for current != t.RootNode {
		n, err := t.Node(ctx, current)
		if err != nil {
			return "", nil, err
		}
		parent, err := t.Node(ctx, n.Parent)
		if err != nil {
			n.Close()
			return "", nil, err
		}
		needed := uint64(len(n.Name) + len(n.Namespace))
		if needed > (math.MaxUint64-size-1024)/8 {
			n.Close()
			parent.Close()
			return "", nil, ErrTreeResource
		}
		size += needed*8 + 1024
		count++
		next := n.Parent
		n.Close()
		parent.Close()
		if next >= current {
			return "", nil, ErrTreeCorrupt
		}
		current = next
	}
	if size > math.MaxUint64-4096 || count > uint64(math.MaxInt) {
		return "", nil, ErrTreeResource
	}
	release, err := t.opts.Admit(ctx, size+4096)
	if err != nil {
		return "", nil, err
	}
	if release == nil {
		return "", nil, ErrTreeResource
	}
	parts := make([]string, 0, int(count))
	current = id
	for current != t.RootNode {
		n, e := t.Node(ctx, current)
		if e != nil {
			release()
			return "", nil, e
		}
		parent, e := t.Node(ctx, n.Parent)
		if e != nil {
			n.Close()
			release()
			return "", nil, e
		}
		parts = append(parts, pathSegment(parent.Kind, n, t.opts.Format))
		current = n.Parent
		n.Close()
		parent.Close()
	}
	var output strings.Builder
	if t.opts.Format == "json" {
		output.WriteByte('$')
	} else if len(parts) == 0 {
		output.WriteByte('/')
	}
	for i := len(parts) - 1; i >= 0; i-- {
		output.WriteString(parts[i])
	}
	return output.String(), release, nil
}
