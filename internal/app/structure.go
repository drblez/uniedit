package app

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/structured"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopStructure владеет лишь binding и disk metadata, без открытых descriptors.
type desktopStructure struct {
	tree                                    *structured.Tree
	generation                              uint64
	root                                    document.RootID
	revision                                document.Revision
	format                                  string
	inputBytes                              uint64
	xpathGeneration, xpathRows, scalarBytes uint64
	xpathKind                               string
	xpathVisible                            bool
}

// desktopStructureRequest адресует numeric event вне action ID bitmask.
const desktopStructureRequest uint64 = 1<<63 | 8

// xpathNodeBit отличает порядковый XPath hit от offset узла lazy tree cache.
const xpathNodeBit uint64 = 1 << 63

// structureGeneration выдаёт уникальный namespace private производных файлов.
func (o *desktopOwner) structureGeneration() (uint64, error) {
	if o.namespace >= math.MaxUint64-1 {
		return 0, document.ErrOverflow
	}
	o.namespace++
	return o.namespace, nil
}

// structureSession закрепляет один Bulk owner и job arena до Close/Wait.
// При read/compute ошибке private cache сохраняется, State/WAL не перезапускается.
func (o *desktopOwner) structureSession(ctx context.Context, r *desktopRecord, buildFormat string, run func(*desktopStructure, *worker.RemoteDirectory, *worker.RemoteFile, *worker.RemoteFile, *structuredBudget) error) (failure error) {
	if r.editor != nil {
		if err := o.capture(ctx, r, nil); err != nil {
			return err
		}
	}
	state := r.source.Document.Snapshot()
	if buildFormat == "" && (r.structure == nil || r.structure.tree.Check(state.RootID, state.Revision) != nil) {
		return structured.ErrTreeStale
	}
	releaseBulk, err := o.pool.AcquireBulk(ctx, true)
	if err != nil {
		return err
	}
	defer releaseBulk()
	memory := &structuredBudget{admit: o.structuredAdmission}
	directory, err := o.pool.OpenRootForRole(ctx, worker.BulkRole, o.options.StatePath, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		return err
	}
	var files []*worker.RemoteFile
	defer func() {
		if r.structure != nil && r.structure.tree != nil {
			r.structure.tree.Detach()
		}
		cleanup, cancel := worker.Detached(ctx)
		defer cancel()
		for i := len(files) - 1; i >= 0; i-- {
			failure = errors.Join(failure, files[i].Close(cleanup))
		}
		failure = errors.Join(failure, directory.Close(cleanup))
		// Shared coordinator восстанавливает только производные/read-only owners после
		// подтверждённого Wait. Его очереди/поиск при этом не запускаются.
		if failure != nil {
			coordinator, e := o.ensureSearches(cleanup)
			if e == nil {
				e = coordinator.recoverSearchOwners(true)
			}
			failure = errors.Join(failure, e)
			if e != nil {
				o.heldStructureBudgets = append(o.heldStructureBudgets, memory)
				memory = nil
			}
		}
		if memory != nil {
			failure = errors.Join(failure, memory.close())
		}
	}()
	open := func(id, gen uint64, mode platform.OpenMode) (*worker.RemoteFile, error) {
		file, err := directory.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: id, Generation: gen}, mode)
		if file != nil {
			files = append(files, file)
		}
		return file, err
	}
	space := func(ctx context.Context, bytes uint64) error {
		observed, err := directory.Space(ctx)
		if err != nil {
			return err
		}
		if bytes > math.MaxUint64-(16<<20) || observed.AvailableBytes < bytes+(16<<20) {
			return platform.ErrDiskSpace
		}
		return nil
	}
	lastProgress := time.Time{}
	progress := func(position structured.Position) error {
		if time.Since(lastProgress) >= 100*time.Millisecond {
			select {
			case o.progress <- DesktopEvent{Kind: "StructureProgress", DocumentID: state.ID, Bytes: position.Offset}:
			default:
			}
			lastProgress = time.Now()
		}
		return ctx.Err()
	}
	st := r.structure
	var input, nodes *worker.RemoteFile
	if buildFormat != "" {
		generation, err := o.structureGeneration()
		if err != nil {
			return err
		}
		st = &desktopStructure{generation: generation, root: state.RootID, revision: state.Revision, format: buildFormat}
		input, err = open(1, generation, platform.CreateNew)
		if err != nil {
			return err
		}
		nodes, err = open(2, generation, platform.CreateNew)
		if err != nil {
			return err
		}
		lease, err := memory.reserve(ctx, 256<<10)
		if err != nil {
			return err
		}
		defer lease()
		buffer := make([]byte, 64<<10)
		err = o.withStructuredInput(ctx, r, func(reader io.Reader) error {
			for {
				n, e := reader.Read(buffer)
				if n > 0 {
					if err := space(ctx, uint64(n)); err != nil {
						return err
					}
					if err := writeStructureFile(ctx, input, buffer[:n], st.inputBytes); err != nil {
						return err
					}
					st.inputBytes += uint64(n)
				}
				if e == io.EOF {
					return nil
				}
				if e != nil {
					return e
				}
				if n == 0 {
					return io.ErrNoProgress
				}
				if err := ctx.Err(); err != nil {
					return err
				}
			}
		})
		if err != nil {
			return err
		}
		if err = input.Sync(ctx); err != nil {
			return err
		}
		st.tree, err = structured.BuildTree(ctx, input, nodes, structured.TreeOptions{Format: buildFormat, RootID: state.RootID, Revision: state.Revision, SourceEncoding: string(state.Format.Encoding), Admit: memory.reserve, Space: space, Progress: progress})
		if err != nil {
			return err
		}
		if err = directory.SyncCache(ctx); err != nil {
			return err
		}
		// Обязательная валидация закончена; до этого прежняя готовая панель сохранена.
		r.structure = st
	} else {
		input, err = open(1, st.generation, platform.ReadOnly)
		if err != nil {
			return err
		}
		nodes, err = open(2, st.generation, platform.ReadWrite)
		if err != nil {
			return err
		}
		if err = st.tree.Rebind(ctx, input, nodes, memory.reserve, space, progress); err != nil {
			return err
		}
	}
	return run(st, directory, input, nodes, memory)
}

// structurePreview ограничивает только label, оставляя полное имя/путь в cache.
func structurePreview(text string) string {
	if len(text) <= 512 {
		return text
	}
	end := 512
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + " … (сокращено)"
}

// structureNumber кодирует uint64 десятичной строкой без потери точности JSON double.
func structureNumber(value uint64) string { return strconv.FormatUint(value, 10) }

// structurePayload закрепляет Root/revision и display generation без uint64→double.
func (o *desktopOwner) structurePayload(r *desktopRecord, st *desktopStructure, parent, up, first, total uint64, title string, rows []qt.StructureRow) ([]byte, error) {
	generation := st.generation
	if st.xpathVisible {
		generation = st.xpathGeneration
	}
	return (qt.StructureState{Document: structureNumber(uint64(r.source.Document.Snapshot().ID)), Root: structureNumber(uint64(st.root)), Revision: structureNumber(uint64(st.revision)), Generation: structureNumber(generation), Parent: structureNumber(parent), Up: structureNumber(up), First: structureNumber(first), Total: structureNumber(total), Title: title, Rows: rows}).Payload()
}

// publishStructure удерживает native cache admission до session Clear ACK.
func (o *desktopOwner) publishStructure(ctx context.Context, data []byte) error {
	if o.structureNativeMemory == nil {
		lease, err := o.admitSearchQuery(ctx, 4<<20)
		if err != nil {
			return err
		}
		o.structureNativeMemory = lease
	}
	_, err := o.client.Call(ctx, qt.Request{Kind: qt.StructurePageCommand}, data)
	return err
}

// structurePage публикует ровно одну полностью построенную страницу direct children.
func (o *desktopOwner) structurePage(ctx context.Context, r *desktopRecord, st *desktopStructure, parent, first uint64) error {
	page, err := st.tree.Children(ctx, parent, first, 128)
	if err != nil {
		return err
	}
	defer page.Close()
	n, err := st.tree.Node(ctx, parent)
	if err != nil {
		return err
	}
	defer n.Close()
	rows := make([]qt.StructureRow, 0, len(page.Nodes))
	for _, node := range page.Nodes {
		name := node.Name
		if node.Prefix != "" {
			name = node.Prefix + ":" + name
		}
		if name == "" {
			name = node.Kind
		}
		container := node.Kind == "object" || node.Kind == "array" || node.Kind == "element" || node.Kind == "document"
		rows = append(rows, qt.StructureRow{ID: structureNumber(node.ID), Name: structurePreview(name), Kind: node.Kind, Children: container})
	}
	st.xpathVisible = false
	name := filepath.Base(r.source.Source.Path)
	if name == "." || name == "" {
		name = "Без имени"
	}
	title := structurePreview(name) + " · Дерево " + strings.ToUpper(st.format) + " · " + structurePreview(n.Kind+" "+n.Name)
	data, err := o.structurePayload(r, st, parent, n.Parent, first, page.Total, title, rows)
	if err != nil {
		return err
	}
	return o.publishStructure(ctx, data)
}

// structureAction выполняет explicit refresh/current-cursor/XPath; текст/history не меняются.
func (o *desktopOwner) structureAction(ctx context.Context, r *desktopRecord, action uint64) (DesktopEvent, error) {
	event := DesktopEvent{Kind: "StructureReady", DocumentID: r.source.Document.Snapshot().ID}
	format := ""
	if action == qt.JSONTreeAction {
		format = "json"
	}
	if action == qt.XMLTreeAction {
		format = "xml"
	}
	if action == qt.XPathAction {
		return event, o.xpathAction(ctx, r)
	}
	err := o.structureSession(ctx, r, format, func(st *desktopStructure, _ *worker.RemoteDirectory, _, _ *worker.RemoteFile, _ *structuredBudget) error {
		if action == qt.StructureCursorAction {
			return o.structureAtCursor(ctx, r, st)
		}
		return o.structurePage(ctx, r, st, st.tree.RootNode, 0)
	})
	return event, err
}

// structureAtCursor вычисляет node той же версии и показывает его родителя.
func (o *desktopOwner) structureAtCursor(ctx context.Context, r *desktopRecord, st *desktopStructure) error {
	offset, err := o.structuredCursor(ctx, r)
	if err != nil {
		return err
	}
	node, err := st.tree.At(ctx, offset)
	if err != nil {
		return err
	}
	defer node.Close()
	parent := node.Parent
	if parent == 0 {
		parent = node.ID
	}
	return o.structurePage(ctx, r, st, parent, node.Ordinal/128*128)
}

// structureRequest проверяет numeric binding до cache чтения, включая поздние Qt события.
func (o *desktopOwner) structureRequest(ctx context.Context, request qt.StructureRequest) (DesktopEvent, error) {
	event := DesktopEvent{Kind: "StructureAction", DocumentID: document.DocumentID(request.Document)}
	r := o.records[event.DocumentID]
	// Позднее событие закрытой панели структуры не требует действия.
	if r == nil || r.structure == nil {
		return event, nil
	}
	st := r.structure
	generation := st.generation
	if st.xpathVisible {
		generation = st.xpathGeneration
	}
	state := r.source.Document.Snapshot()
	// Дерево прежней версии документа перестраивается по текущему тексту вместо
	// отказа; позднее событие прежней выдачи той же версии не требует действия.
	if st.tree.Check(state.RootID, state.Revision) != nil {
		action := uint64(qt.JSONTreeAction)
		if st.format == "xml" {
			action = qt.XMLTreeAction
		}
		return o.structureAction(ctx, r, action)
	}
	if request.Revision != uint64(st.revision) || request.Generation != generation {
		return event, nil
	}
	err := o.structureSession(ctx, r, "", func(st *desktopStructure, d *worker.RemoteDirectory, input, _ *worker.RemoteFile, _ *structuredBudget) error {
		switch request.Action {
		case 1:
			if st.xpathVisible {
				return o.xpathPage(ctx, r, st, d, request.First)
			}
			return o.structurePage(ctx, r, st, request.Node, request.First)
		case 4:
			return o.structureAtCursor(ctx, r, st)
		case 5:
			return o.structurePage(ctx, r, st, st.tree.RootNode, 0)
		}
		id := request.Node
		if id&xpathNodeBit != 0 {
			if st.xpathKind != "nodes" {
				if request.Action == 3 {
					return o.copyXPathScalar(ctx, st, d)
				}
				return structured.ErrXPath
			}
			hit, err := o.xpathHit(ctx, st, d, id&^xpathNodeBit)
			if err != nil {
				return err
			}
			if request.Action == 2 {
				return o.structureNavigate(ctx, r, input, hit.Start, hit.End)
			}
			if hit.Kind == "document" {
				id = st.tree.RootNode
			} else {
				node, err := st.tree.At(ctx, hit.Start)
				if err != nil {
					return err
				}
				defer node.Close()
				id = node.ID
			}
		}
		if request.Action == 2 {
			node, err := st.tree.Node(ctx, id)
			if err != nil {
				return err
			}
			defer node.Close()
			return o.structureNavigate(ctx, r, input, node.Start, node.End)
		}
		path, release, err := st.tree.Path(ctx, id)
		if err != nil {
			return err
		}
		defer release()
		return o.copyStructureText(ctx, uint64(len(path)), func(emit func([]byte) error) error {
			for offset := 0; offset < len(path); {
				end := min(len(path), offset+64<<10)
				if err := emit([]byte(path[offset:end])); err != nil {
					return err
				}
				offset = end
			}
			return nil
		})
	})
	return event, err
}

// structureNavigate преобразует source span лишь после current binding проверки.
func (o *desktopOwner) structureNavigate(ctx context.Context, r *desktopRecord, input *worker.RemoteFile, first, last uint64) error {
	starts, ends, err := structurePositions(ctx, input, first, last)
	if err != nil {
		return err
	}
	if _, err = o.client.Call(ctx, o.request(r, qt.ShowViewCommand), nil); err != nil {
		return err
	}
	o.active = r.source.Document.Snapshot().ID
	if err = o.revealStructuredRange(ctx, r, starts, ends); err != nil {
		return err
	}
	return o.tabMetadata(ctx, r)
}

// structurePositions считает Unicode/CRLF координаты без materialize prefix.
func structurePositions(ctx context.Context, input document.PageBackend, first, last uint64) (structured.Position, structured.Position, error) {
	var a, b structured.Position
	if first > last {
		return a, b, structured.ErrTreeCorrupt
	}
	reader := bufio.NewReaderSize(&structureReader{ctx: ctx, file: input}, 64<<10)
	position := structured.Position{Line: 1, Column: 1}
	cr := false
	for {
		if position.Offset == first {
			a = position
		}
		if position.Offset == last {
			b = position
			return a, b, nil
		}
		if position.Offset > last {
			return a, b, structured.ErrTreeCorrupt
		}
		ch, size, err := reader.ReadRune()
		if err != nil {
			return a, b, err
		}
		if ch == utf8.RuneError && size == 1 {
			return a, b, sourceEncodingError()
		}
		position.Offset += uint64(size)
		switch ch {
		case '\r':
			position.Line++
			position.Column = 1
			cr = true
		case '\n':
			if !cr {
				position.Line++
			}
			position.Column = 1
			cr = false
		default:
			position.Column++
			cr = false
		}
		if err = ctx.Err(); err != nil {
			return a, b, err
		}
	}
}

// structureReader ограничивает controlled UTF-8 cache reader контекстом job.
type structureReader struct {
	ctx    context.Context
	file   document.PageBackend
	offset uint64
}

// Read заполняет заимствованный p следующими bytes controlled snapshot
// под сохранённым ctx. Возвращает count/error и сдвигает offset лишь на
// реально прочитанное; файл и его physical owner остаются у операции.
func (r *structureReader) Read(p []byte) (int, error) {
	n, err := r.file.ReadAt(r.ctx, p, int64(r.offset))
	r.offset += uint64(n)
	return n, err
}

// sourceEncodingError не раскрывает исходные bytes в диагностике.
func sourceEncodingError() error { return structured.ErrTreeCorrupt }

// copyStructureText публикует полный UTF-8 path/scalar одним shared clipboard Commit.
func (o *desktopOwner) copyStructureText(ctx context.Context, size uint64, stream func(func([]byte) error) error) (failure error) {
	if size > (math.MaxUint64-(2<<20))/4 {
		return worker.ErrNoMemory
	}
	lease, err := o.admitSearchQuery(ctx, size*4+2<<20)
	if err != nil {
		return err
	}
	defer lease.Release()
	token := o.operation
	call := func(kind uint32, offset uint64, data []byte) error {
		_, err := o.client.Call(ctx, qt.Request{Kind: kind, Arg0: offset, Arg1: token}, data)
		return err
	}
	if err = call(qt.ClipboardBeginCommand, size, nil); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			cleanup, cancel := worker.Detached(ctx)
			defer cancel()
			_, e := o.client.Call(cleanup, qt.Request{Kind: qt.ClipboardAbortCommand, Arg1: token}, nil)
			failure = errors.Join(failure, e)
		}
	}()
	var offset uint64
	if err = stream(func(data []byte) error {
		if uint64(len(data)) > size-offset {
			return ErrInvalid
		}
		if err := call(qt.ClipboardChunkCommand, offset, data); err != nil {
			return err
		}
		offset += uint64(len(data))
		return nil
	}); err != nil {
		return err
	}
	if offset != size {
		return ErrInvalid
	}
	if err = call(qt.ClipboardCommitCommand, size, nil); err != nil {
		return err
	}
	done = true
	return nil
}

// writeStructureFile не повторяет short write и проверяет OS signed offset.
func writeStructureFile(ctx context.Context, file document.PageBackend, data []byte, offset uint64) error {
	if offset > math.MaxInt64 || uint64(len(data)) > math.MaxInt64-offset {
		return document.ErrOverflow
	}
	n, err := file.WriteAt(ctx, data, int64(offset))
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	return err
}
