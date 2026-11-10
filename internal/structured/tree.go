package structured

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"hash"
	"hash/crc32"
	"io"
	"math"
	"strings"
)

var (
	// ErrTreeStale запрещает навигацию/cache другой версии документа.
	ErrTreeStale = errors.New("дерево устарело: обновите структуру текущего документа")
	// ErrTreeResource означает отказ до выделения ресурса дерева/XPath.
	ErrTreeResource = errors.New("недостаточно ресурса структуры")
	// ErrTreeCorrupt означает повреждённые cache metadata, не исходный документ.
	ErrTreeCorrupt = errors.New("повреждены данные дерева")
)

// TreeOptions задаёт binding immutable UTF-8 snapshot и controlled admission.
type TreeOptions struct {
	// Format — json/xml; RootID/Revision закрепляют исходный root, не cache.
	Format   string
	RootID   document.RootID
	Revision document.Revision
	// SourceEncoding согласует исходную XML declaration после UTF-8 декодирования.
	SourceEncoding string
	// Progress получает только исходные численные позиции; callback отменяет job ошибкой.
	Progress func(Position) error
	// Admit допускает память до allocation; Space проверяет bytes перед cache write.
	Admit Admission
	Space func(context.Context, uint64) error
}

// StructureNode хранит исходные UTF-8 offsets и lazy DocRange binding.
// Names/URI разделены, JSON дубли имеют Duplicate с единицы; Ordinal с нуля.
// Node не владеет input/cache файлами. Close освобождает только admission чтения.
type StructureNode struct {
	// ID — offset CRC frame в cache; Parent — такой же ID либо ноль у root.
	ID, Parent uint64
	// Ordinal — номер среди всех детей; Duplicate — среди одноимённых одного kind.
	Ordinal, Duplicate uint64
	// Kind — document/object/array/string/number/boolean/null/element/attribute/text/comment/pi.
	Kind string
	// Name/Prefix/Namespace — исходное имя и expanded URI, без потери JSON дублей.
	Name, Prefix, Namespace string
	// Start/End — UTF-8 byte span исходного snapshot; Depth — grammar depth.
	Start, End, Depth uint64
	// RootID/Revision связывают node с исходной версией. DocRange разрешается Resolve.
	RootID   document.RootID
	Revision document.Revision
	release  func()
}

// Close идемпотентно освобождает owned node lease; после вызова строки не используются.
func (n *StructureNode) Close() {
	if n != nil && n.release != nil {
		n.release()
		n.release = nil
	}
}

// NodePage владеет одной страницей до 128 детей; Total — полный uint64 счётчик.
type NodePage struct {
	// Parent/First — исходный cache node и первый ordinal с нуля.
	Parent, First, Total uint64
	// Nodes содержит только запрошенную страницу, не весь DOM.
	Nodes   []StructureNode
	release func()
}

// Close освобождает все owned metadata страницы; cache/snapshot остаются у Tree.
func (p *NodePage) Close() {
	if p != nil {
		for i := range p.Nodes {
			p.Nodes[i].Close()
		}
		p.Nodes = nil
		if p.release != nil {
			p.release()
			p.release = nil
		}
	}
}

// Tree лениво сканирует проверенный snapshot для одной страницы детей.
// Cache содержит только раскрытые metadata/родителей; ни Go, ни Qt не строят DOM.
// Повторное раскрытие может перечитать snapshot; parser и память остаются bounded.
// Методы сериализует один владелец, input/cache backends закрывает caller.
type Tree struct {
	// RootNode — первый подтверждённый cache node, единственная обязательная запись.
	RootNode     uint64
	opts         TreeOptions
	input, cache document.PageBackend
	size, end    uint64
	failed       bool
	inputSHA     [32]byte
}

// treeReader даёт parser последовательное чтение controlled PageBackend.
type treeReader struct {
	ctx    context.Context
	file   document.PageBackend
	offset uint64
	digest hash.Hash
}

// Read под сохранённым ctx заполняет заимствованный p из immutable file,
// возвращает count/error и продвигает offset. При digest дополнительно
// хеширует только реально прочитанный prefix; владение file не забирает.
func (r *treeReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.file.ReadAt(r.ctx, p, int64(r.offset))
	r.offset += uint64(n)
	if r.digest != nil && n > 0 {
		_, _ = r.digest.Write(p[:n])
	}
	return n, err
}

// treeWrite пишет ограниченными кадрами, не скрывает short write повтором.
func treeWrite(ctx context.Context, file document.PageBackend, data []byte, offset uint64) error {
	if offset > math.MaxInt64 || uint64(len(data)) > math.MaxInt64-offset {
		return ErrTreeResource
	}
	for len(data) > 0 {
		n := min(len(data), 64<<10)
		written, err := file.WriteAt(ctx, data[:n], int64(offset))
		if err != nil {
			return err
		}
		if written != n {
			return io.ErrShortWrite
		}
		offset += uint64(n)
		data = data[n:]
	}
	return nil
}

// BuildTree полностью валидирует immutable input до публикации root metadata.
// ctx управляет отменой, input — уже декодированный UTF-8 snapshot, cache — пустой
// private derived файл. Возвращает ленивое дерево или ошибку; документ не изменяется.
func BuildTree(ctx context.Context, input, cache document.PageBackend, opts TreeOptions) (*Tree, error) {
	if ctx == nil || input == nil || cache == nil || opts.Admit == nil || opts.RootID == 0 || opts.Revision == 0 || (opts.Format != "json" && opts.Format != "xml") {
		return nil, ErrTreeCorrupt
	}
	size, err := input.Size(ctx)
	if err != nil {
		return nil, err
	}
	if size > math.MaxInt64 {
		return nil, ErrTreeResource
	}
	cacheSize, err := cache.Size(ctx)
	if err != nil {
		return nil, err
	}
	if cacheSize != 0 {
		return nil, ErrTreeCorrupt
	}
	tree := &Tree{opts: opts, input: input, cache: cache, size: size, end: 96}
	root := StructureNode{Kind: "document", Start: 0, End: size, Duplicate: 1}
	reader := &treeReader{ctx: ctx, file: input, digest: sha256.New()}
	if opts.Format == "json" {
		err = ValidateJSON(ctx, reader, JSONOptions{Admit: opts.Admit, Progress: opts.Progress, Visit: func(e JSONEvent) error {
			if e.Depth == 0 && !e.Key {
				root.Kind = e.Kind
				root.Start = e.Start.Offset
				root.End = e.End.Offset
			}
			return nil
		}})
	} else {
		err = ValidateXML(ctx, reader, XMLOptions{Admit: opts.Admit, SourceEncoding: opts.SourceEncoding, Progress: opts.Progress})
	}
	if err != nil {
		return nil, err
	}
	copy(tree.inputSHA[:], reader.digest.Sum(nil))
	var header [96]byte
	copy(header[:], "UST1")
	binary.LittleEndian.PutUint32(header[4:], 1)
	binary.LittleEndian.PutUint64(header[8:], uint64(opts.RootID))
	binary.LittleEndian.PutUint64(header[16:], uint64(opts.Revision))
	binary.LittleEndian.PutUint64(header[24:], size)
	binary.LittleEndian.PutUint32(header[92:], crc32.ChecksumIEEE(header[:92]))
	copy(header[32:64], tree.inputSHA[:])
	binary.LittleEndian.PutUint32(header[92:], crc32.ChecksumIEEE(header[:92]))
	if err = treeWrite(ctx, cache, header[:], 0); err != nil {
		return nil, err
	}
	root.RootID = opts.RootID
	root.Revision = opts.Revision
	if err = tree.append(ctx, &root); err != nil {
		return nil, err
	}
	if err = cache.Sync(ctx); err != nil {
		return nil, err
	}
	tree.RootNode = root.ID
	return tree, nil
}

// Check проверяет текущие root/revision до любой навигации/apply native результата.
// root/revision принадлежат caller; nil означает только точное совпадение binding.
func (t *Tree) Check(root document.RootID, revision document.Revision) error {
	if t == nil || t.failed || root != t.opts.RootID || revision != t.opts.Revision {
		return ErrTreeStale
	}
	return nil
}

// append сохраняет полный CRC frame после admission и проверки доступного места.
func (t *Tree) append(ctx context.Context, node *StructureNode) error {
	if t.failed {
		return ErrTreeCorrupt
	}
	estimate := uint64(len(node.Name) + len(node.Prefix) + len(node.Namespace))
	if estimate > (math.MaxUint64-4096)/8 {
		return ErrTreeResource
	}
	release, err := t.opts.Admit(ctx, estimate*8+4096)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrTreeResource
	}
	defer release()
	node.ID = t.end
	node.RootID = t.opts.RootID
	node.Revision = t.opts.Revision
	body, err := json.Marshal(node)
	if err != nil {
		return err
	}
	if t.end > math.MaxInt64-16 || uint64(len(body)) > math.MaxInt64-t.end-16 {
		return ErrTreeResource
	}
	if t.opts.Space != nil {
		if err = t.opts.Space(ctx, uint64(len(body))+16); err != nil {
			return err
		}
	}
	var h [16]byte
	binary.LittleEndian.PutUint64(h[:], uint64(len(body)))
	binary.LittleEndian.PutUint32(h[8:], crc32.ChecksumIEEE(body))
	if err = treeWrite(ctx, t.cache, h[:], t.end); err == nil {
		err = treeWrite(ctx, t.cache, body, t.end+16)
	}
	if err != nil {
		t.failed = true
		return err
	}
	t.end += 16 + uint64(len(body))
	return nil
}

// Node читает один CRC frame по id; ctx ограничивает controlled I/O.
// Возвращает owned metadata с Close либо ошибку. ID не принимается за source offset.
func (t *Tree) Node(ctx context.Context, id uint64) (StructureNode, error) {
	if ctx == nil || t == nil || t.cache == nil || t.opts.Admit == nil || id < 96 || id > t.end || t.end-id < 16 {
		return StructureNode{}, ErrTreeCorrupt
	}
	var h [16]byte
	n, err := t.cache.ReadAt(ctx, h[:], int64(id))
	if err != nil || n != 16 {
		return StructureNode{}, errors.Join(ErrTreeCorrupt, err)
	}
	length := binary.LittleEndian.Uint64(h[:])
	if length == 0 || length > t.end-id-16 || length > uint64(math.MaxInt) || length > (math.MaxUint64-4096)/8 {
		return StructureNode{}, ErrTreeCorrupt
	}
	release, err := t.opts.Admit(ctx, length*8+4096)
	if err != nil {
		return StructureNode{}, err
	}
	if release == nil {
		return StructureNode{}, ErrTreeResource
	}
	fail := func(e error) (StructureNode, error) { release(); return StructureNode{}, e }
	body := make([]byte, int(length))
	for offset := uint64(0); offset < length; {
		end := min(length, offset+64<<10)
		n, e := t.cache.ReadAt(ctx, body[offset:end], int64(id+16+offset))
		if e != nil || uint64(n) != end-offset {
			return fail(errors.Join(ErrTreeCorrupt, e))
		}
		offset = end
	}
	var node StructureNode
	if crc32.ChecksumIEEE(body) != binary.LittleEndian.Uint32(h[8:]) || json.Unmarshal(body, &node) != nil || node.ID != id || node.Start > node.End || node.End > t.size || node.RootID != t.opts.RootID || node.Revision != t.opts.Revision {
		return fail(ErrTreeCorrupt)
	}
	node.release = release
	return node, nil
}

// treeNamedKey определяет группу JSON дублей либо XML expanded siblings.
type treeNamedKey struct{ kind, name, uri string }

// nodeKey объединяет JSON значения разных kind под одним property name.
func nodeKey(n StructureNode) treeNamedKey {
	kind := n.Kind
	switch kind {
	case "object", "array", "string", "number", "boolean", "null":
		kind = ""
	}
	return treeNamedKey{kind, n.Name, n.Namespace}
}

// jsonName декодирует только один ключ; длина не имеет продуктового максимума.
func (t *Tree) jsonName(ctx context.Context, first, last uint64) (string, func(), error) {
	if last < first || last > t.size || last-first > uint64(math.MaxInt) || last-first > (math.MaxUint64-4096)/8 {
		return "", nil, ErrTreeCorrupt
	}
	release, err := t.opts.Admit(ctx, (last-first)*8+4096)
	if err != nil {
		return "", nil, err
	}
	if release == nil {
		return "", nil, ErrTreeResource
	}
	data := make([]byte, int(last-first))
	for offset := uint64(0); offset < uint64(len(data)); {
		end := min(uint64(len(data)), offset+64<<10)
		n, e := t.input.ReadAt(ctx, data[offset:end], int64(first+offset))
		if e != nil || uint64(n) != end-offset {
			release()
			return "", nil, errors.Join(ErrTreeCorrupt, e)
		}
		offset = end
	}
	var name string
	if json.Unmarshal(data, &name) != nil {
		release()
		return "", nil, ErrTreeCorrupt
	}
	return name, release, nil
}

// scanChildren читает один полный snapshot, выдавая только direct children parent.
// Порядок закрывающих событий совпадает с исходным порядком непосредственных детей.
func (t *Tree) scanChildren(ctx context.Context, parent StructureNode, emit func(StructureNode) error) (uint64, error) {
	if parent.Kind != "object" && parent.Kind != "array" && parent.Kind != "element" && parent.Kind != "document" {
		return 0, nil
	}
	depth := parent.Depth + 1
	if parent.Kind == "document" {
		depth = 0
	}
	var total uint64
	visit := func(node StructureNode) error {
		if node.Depth != depth || node.Start < parent.Start || node.End > parent.End {
			return nil
		}
		if total == math.MaxUint64 {
			return ErrTreeResource
		}
		node.Parent = parent.ID
		node.Ordinal = total
		node.RootID = t.opts.RootID
		node.Revision = t.opts.Revision
		total++
		return emit(node)
	}
	reader := &treeReader{ctx: ctx, file: t.input}
	var err error
	if t.opts.Format == "json" {
		var keyFirst, keyLast uint64
		err = ValidateJSON(ctx, reader, JSONOptions{Admit: t.opts.Admit, Progress: t.opts.Progress, Visit: func(e JSONEvent) error {
			if e.Depth != depth {
				return nil
			}
			if e.Key {
				keyFirst, keyLast = e.Start.Offset, e.End.Offset
				return nil
			}
			node := StructureNode{Kind: e.Kind, Depth: e.Depth, Start: e.Start.Offset, End: e.End.Offset}
			if parent.Kind == "object" {
				name, release, e := t.jsonName(ctx, keyFirst, keyLast)
				if e != nil {
					return e
				}
				defer release()
				node.Name = name
			}
			return visit(node)
		}})
	} else {
		var pending *StructureNode
		flush := func() error {
			if pending == nil {
				return nil
			}
			node := *pending
			pending = nil
			return visit(node)
		}
		err = ValidateXML(ctx, reader, XMLOptions{Admit: t.opts.Admit, SourceEncoding: t.opts.SourceEncoding, Progress: t.opts.Progress, Visit: func(e XMLEvent) error {
			if e.Kind == "text" && e.Depth == depth && e.Start.Offset >= parent.Start && e.End.Offset <= parent.End {
				// Adjacent CharData/CDATA представляют один XPath text node;
				// source span включает разметку между исходными фрагментами.
				if pending == nil {
					pending = &StructureNode{Kind: "text", Depth: e.Depth, Start: e.Start.Offset, End: e.End.Offset}
				} else {
					pending.End = e.End.Offset
				}
				return nil
			}
			if err := flush(); err != nil {
				return err
			}
			return visit(StructureNode{Kind: e.Kind, Name: e.Local, Prefix: e.Prefix, Namespace: e.Namespace, Depth: e.Depth, Start: e.Start.Offset, End: e.End.Offset})
		}})
		if err == nil {
			err = flush()
		}
	}
	return total, err
}

// Children возвращает страницу count≤128 с first, записав только выбранные nodes.
// ctx ограничивает parse/I/O. Неполный/отменённый parse не публикует NodePage.
// Duplicate вычисляется вторым bounded проходом по именам только выбранной страницы.
func (t *Tree) Children(ctx context.Context, parentID, first uint64, count uint32) (page *NodePage, failure error) {
	if count == 0 || count > 128 {
		return nil, ErrTreeCorrupt
	}
	parent, err := t.Node(ctx, parentID)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	release, err := t.opts.Admit(ctx, uint64(count)*1024+4096)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, ErrTreeResource
	}
	page = &NodePage{release: release, Parent: parentID, First: first, Nodes: make([]StructureNode, 0, int(count))}
	defer func() {
		if failure != nil {
			page.Close()
			page = nil
		}
	}()
	page.Total, err = t.scanChildren(ctx, parent, func(node StructureNode) error {
		if node.Ordinal < first || node.Ordinal-first >= uint64(count) {
			return nil
		}
		size := uint64(len(node.Name) + len(node.Namespace) + len(node.Prefix))
		if size > (math.MaxUint64-2048)/8 {
			return ErrTreeResource
		}
		release, err := t.opts.Admit(ctx, size*8+2048)
		if err != nil {
			return err
		}
		if release == nil {
			return ErrTreeResource
		}
		node.Name = strings.Clone(node.Name)
		node.Prefix = strings.Clone(node.Prefix)
		node.Namespace = strings.Clone(node.Namespace)
		node.release = release
		page.Nodes = append(page.Nodes, node)
		return nil
	})
	if err != nil {
		return page, err
	}
	if err = t.duplicates(ctx, parent, page.Nodes); err != nil {
		return page, err
	}
	for i := range page.Nodes {
		if err = t.append(ctx, &page.Nodes[i]); err != nil {
			return page, err
		}
	}
	if err = t.cache.Sync(ctx); err != nil {
		return page, err
	}
	return page, nil
}

// duplicates хранит счётчики лишь имён возвращаемой страницы, не всех siblings.
func (t *Tree) duplicates(ctx context.Context, parent StructureNode, nodes []StructureNode) error {
	if len(nodes) == 0 {
		return nil
	}
	if parent.Kind == "array" {
		return nil
	}
	counts := make(map[treeNamedKey]uint64, len(nodes))
	for _, n := range nodes {
		counts[nodeKey(n)] = 0
	}
	_, err := t.scanChildren(ctx, parent, func(n StructureNode) error {
		key := nodeKey(n)
		if count, ok := counts[key]; ok {
			if count == math.MaxUint64 {
				return ErrTreeResource
			}
			count++
			counts[key] = count
			for i := range nodes {
				if nodes[i].Ordinal == n.Ordinal {
					nodes[i].Duplicate = count
					break
				}
			}
		}
		return nil
	})
	return err
}

// At возвращает глубочайший node, содержащий UTF-8 offset текущего snapshot.
// ctx ограничивает lazy проходы; caller проверяет текущую revision через Check.
// Результат владеет Close, parents сохраняются в disk cache для Path/Up.
func (t *Tree) At(ctx context.Context, offset uint64) (StructureNode, error) {
	if offset > t.size {
		return StructureNode{}, ErrTreeCorrupt
	}
	node, err := t.Node(ctx, t.RootNode)
	if err != nil {
		return StructureNode{}, err
	}
	for {
		var selected StructureNode
		found := false
		_, err = t.scanChildren(ctx, node, func(n StructureNode) error {
			if n.Start <= offset && (offset < n.End || n.Start == n.End && offset == n.Start) {
				if found {
					selected.Close()
				}
				size := uint64(len(n.Name) + len(n.Prefix) + len(n.Namespace))
				if size > (math.MaxUint64-4096)/8 {
					return ErrTreeResource
				}
				release, err := t.opts.Admit(ctx, size*8+4096)
				if err != nil {
					return err
				}
				if release == nil {
					return ErrTreeResource
				}
				selected = n
				selected.release = release
				found = true
				selected.Name = strings.Clone(n.Name)
				selected.Prefix = strings.Clone(n.Prefix)
				selected.Namespace = strings.Clone(n.Namespace)
			}
			return nil
		})
		if err != nil {
			selected.Close()
			node.Close()
			return StructureNode{}, err
		}
		if !found {
			return node, nil
		}
		candidates := []StructureNode{selected}
		if err = t.duplicates(ctx, node, candidates); err != nil {
			selected.Close()
			node.Close()
			return StructureNode{}, err
		}
		selected = candidates[0]
		if err = t.append(ctx, &selected); err != nil {
			selected.Close()
			node.Close()
			return StructureNode{}, err
		}
		if err = t.cache.Sync(ctx); err != nil {
			selected.Close()
			node.Close()
			return StructureNode{}, err
		}
		selected.Close()
		node.Close()
		node, err = t.Node(ctx, selected.ID)
		if err != nil {
			return StructureNode{}, err
		}
	}
}

// Resolve проверяет binding и преобразует source UTF-8 span в настоящий DocRange.
// mapper принадлежит текущему immutable root/SourceRoot; stale/malformed результат
// не применяется. Функция не меняет документ/выделение, возвращает range либо ошибку.
func (t *Tree) Resolve(ctx context.Context, id uint64, root document.RootID, revision document.Revision, mapper func(context.Context, uint64, uint64) (document.DocRange, error)) (document.DocRange, error) {
	if err := t.Check(root, revision); err != nil {
		return document.DocRange{}, err
	}
	if mapper == nil {
		return document.DocRange{}, ErrTreeCorrupt
	}
	n, err := t.Node(ctx, id)
	if err != nil {
		return document.DocRange{}, err
	}
	defer n.Close()
	span, err := mapper(ctx, n.Start, n.End)
	if err != nil {
		return document.DocRange{}, err
	}
	if span.Start.RootID != root || span.End.RootID != root {
		return document.DocRange{}, ErrTreeStale
	}
	return span, span.Validate()
}

// Detach забывает закрываемые caller backends и job admission между действиями.
// Immutable binding/end/root metadata остаются для следующего Rebind.
func (t *Tree) Detach() {
	if t != nil {
		t.input = nil
		t.cache = nil
		t.opts.Admit = nil
		t.opts.Space = nil
		t.opts.Progress = nil
	}
}

// Rebind проверяет header/size нового controlled owner перед повторным чтением.
// ctx — срок I/O, input/cache — те же private immutable snapshot/cache имена,
// admit/space — новый job budget. Неизвестный хвост не продолжается.
func (t *Tree) Rebind(ctx context.Context, input, cache document.PageBackend, admit Admission, space func(context.Context, uint64) error, progress ...func(Position) error) error {
	if t == nil || t.failed || input == nil || cache == nil || admit == nil {
		return ErrTreeCorrupt
	}
	var h [96]byte
	n, err := cache.ReadAt(ctx, h[:], 0)
	if err != nil || n != 96 || string(h[:4]) != "UST1" || binary.LittleEndian.Uint32(h[4:]) != 1 || binary.LittleEndian.Uint64(h[8:]) != uint64(t.opts.RootID) || binary.LittleEndian.Uint64(h[16:]) != uint64(t.opts.Revision) || binary.LittleEndian.Uint64(h[24:]) != t.size || crc32.ChecksumIEEE(h[:92]) != binary.LittleEndian.Uint32(h[92:]) || !bytes.Equal(h[32:64], t.inputSHA[:]) {
		return errors.Join(ErrTreeCorrupt, err)
	}
	size, err := cache.Size(ctx)
	if err != nil {
		return err
	}
	if size != t.end {
		return ErrTreeCorrupt
	}
	size, err = input.Size(ctx)
	if err != nil {
		return err
	}
	if size != t.size {
		return ErrTreeStale
	}
	release, err := admit(ctx, 128<<10)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrTreeResource
	}
	defer release()
	digest := sha256.New()
	reader := &treeReader{ctx: ctx, file: input}
	if _, err = io.CopyBuffer(digest, reader, make([]byte, 64<<10)); err != nil {
		return err
	}
	if !bytes.Equal(digest.Sum(nil), t.inputSHA[:]) {
		return ErrTreeCorrupt
	}
	t.input = input
	t.cache = cache
	t.opts.Admit = admit
	t.opts.Space = space
	if len(progress) > 0 {
		t.opts.Progress = progress[0]
	}
	return nil
}
