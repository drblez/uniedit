//go:build integration

package qtprobe

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

type guiView struct {
	id                                    qt.Handle
	requestID, root, revision, generation uint64
}

func (g *guiView) call(t *testing.T, kind uint32, arg0, arg1 uint64, flags uint32, data []byte) qt.Event {
	t.Helper()
	g.requestID++
	request := qt.Request{ID: g.requestID, Kind: kind, View: g.id, DocumentID: 7, ExpectedRevision: g.revision, WindowGeneration: g.generation, Arg0: arg0, Arg1: arg1, Flags: flags}
	if kind == qt.BarrierCommand {
		request.View = 0
	}
	var err error
	if data != nil {
		request.Payload, err = qt.NewPayload(data)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err = application.Submit(request); err != nil {
		t.Fatal(err)
	}
	if request.Payload != 0 {
		if err = qt.FreePayload(request.Payload); err != nil {
			t.Fatal(err)
		}
	}
	until := time.Now().Add(5 * time.Second)
	for time.Now().Before(until) {
		event, ok, err := application.Poll()
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			time.Sleep(100 * time.Microsecond)
			continue
		}
		if event.RequestID != request.ID || event.Kind != qt.Acknowledged || event.Status != qt.OK {
			if event.Payload != 0 {
				_ = qt.FreePayload(event.Payload)
			}
			t.Fatalf("неожиданный native ответ: kind=%d status=%d", event.Kind, event.Status)
		}
		return event
	}
	t.Fatal("native ответ не получен")
	return qt.Event{}
}
func (g *guiView) proposal(t *testing.T) []qt.EditFrame {
	t.Helper()
	var result []qt.EditFrame
	until := time.Now().Add(5 * time.Second)
	for time.Now().Before(until) {
		event, ok, err := application.Poll()
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			time.Sleep(100 * time.Microsecond)
			continue
		}
		frame, err := qt.DecodeEditFrame(event)
		if err != nil {
			t.Fatal(err)
		}
		if frame.Event.View != g.id || frame.Event.DocumentID != 7 || frame.Event.Revision != g.revision || frame.Event.WindowGeneration != g.generation {
			t.Fatal("устаревшее предложение")
		}
		result = append(result, frame)
		if event.Kind == qt.EditEndEvent {
			return result
		}
	}
	t.Fatal("предложение ввода не получено")
	return nil
}

type resolvedRange struct {
	local      document.LocalRange
	span       document.DocRange
	revision   document.Revision
	generation uint64
}

func (m resolvedRange) Range(start, end uint64, revision document.Revision, generation uint64) (document.DocRange, error) {
	if start != m.local.Start || end != m.local.End || revision != m.revision || generation != m.generation {
		return document.DocRange{}, document.ErrStale
	}
	return m.span, nil
}

func streamRoot(ctx context.Context, directory *worker.RemoteDirectory, root *document.Root, start, length uint64, emit func([]byte) error) error {
	if start > root.Stats().StoredBytes || length > root.Stats().StoredBytes-start {
		return document.ErrInvalid
	}
	position := uint64(0)
	stop := start + length
	buffer := make([]byte, 256<<10)
	return root.Walk(ctx, func(piece document.Piece) (result error) {
		next := position + piece.Length
		local := uint64(0)
		if start > position {
			local = min(piece.Length, start-position)
		}
		count := uint64(0)
		if position < stop && next > start {
			count = min(piece.Length-local, stop-(position+local))
		}
		position = next
		if count == 0 {
			return nil
		}
		if piece.Encoding != document.UTF8 {
			return document.ErrInvalid
		}
		kind := platform.BaseObject
		if piece.Kind == document.AddPiece {
			kind = platform.AddObject
		}
		file, err := directory.OpenObject(ctx, platform.ObjectName{Kind: kind, ID: piece.StoreID, Generation: piece.Generation}, platform.ReadOnly)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, file.Close(ctx)) }()
		for offset := uint64(0); offset < count; {
			size := min(uint64(len(buffer)), count-offset)
			n, err := file.ReadAt(ctx, buffer[:size], int64(piece.Start+local+offset))
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if uint64(n) != size {
				return io.ErrUnexpectedEOF
			}
			if err = emit(buffer[:n]); err != nil {
				return err
			}
			offset += uint64(n)
		}
		return nil
	})
}
func (g *guiView) load(t *testing.T, ctx context.Context, directory *worker.RemoteDirectory, root *document.Root, start, length uint64, mode uint32) {
	t.Helper()
	g.generation++
	g.root = uint64(root.ID())
	g.call(t, qt.BeginProjectionCommand, g.root, length, mode, nil)
	offset := uint64(0)
	err := streamRoot(ctx, directory, root, start, length, func(data []byte) error {
		g.call(t, qt.AppendProjectionCommand, offset, 0, 0, data)
		offset += uint64(len(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	g.call(t, qt.FinishProjectionCommand, 0, 0, 0, nil)
}

func TestRootNativeApply64MiBAndModeHistory(t *testing.T) {
	stage := time.Now()

	executable := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(executable) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_WORKER")
	}
	profile, err := os.MkdirTemp("", "uniedit-root-native-")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := worker.NewPool(executable, worker.DefaultIOPolicy())
	if err != nil {
		_ = os.RemoveAll(profile)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := pool.Wait(ctx); err != nil {
			t.Error(err)
			return // Файлы живого владельца сохраняются для обследования.
		}
		if err := os.RemoveAll(profile); err != nil {
			t.Error(err)
		}
	})
	parent, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	ctx := worker.WithOperationID(parent, 1)
	base, err := filepath.EvalSymlinks(profile)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := pool.OpenStateRoot(ctx, filepath.Join(base, "profile"), []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := directory.OpenObject(ctx, platform.ObjectName{Kind: platform.RootObject, ID: 1, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := document.OpenPageStore(ctx, metadata, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	data, err := directory.OpenObject(ctx, platform.ObjectName{Kind: platform.BaseObject, ID: 1, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	builder, err := document.NewStoreBuilder(ctx, pages, data, 1, 1, document.BasePiece, document.UTF8)
	if err != nil {
		t.Fatal(err)
	}
	const fixtureBytes = 64 << 20
	chunk := make([]byte, 256<<10)
	for index := range chunk {
		chunk[index] = 'a'
		if index%64 == 63 {
			chunk[index] = '\n'
		}
	}
	for offset := 0; offset < fixtureBytes; offset += len(chunk) {
		if _, err = builder.Append(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	sealed, err := builder.Seal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = data.Close(ctx); err != nil {
		t.Fatal(err)
	}
	piece, err := sealed.Piece(0, fixtureBytes, document.Count{Known: true, Value: fixtureBytes}, document.Count{Known: true, Value: fixtureBytes / 64})
	if err != nil {
		t.Fatal(err)
	}
	used := false
	root, err := document.CreateRoot(ctx, pages, 1, document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}, document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) {
		if used {
			return document.Piece{}, io.EOF
		}
		used = true
		return piece, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	initial := root.ID()
	t.Logf("profile preparation: %s", time.Since(stage))
	stage = time.Now()
	history, err := document.CreateHistory(ctx, pages, 1, root.Reference(), 1)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: 7, RootID: root.ID(), HistoryID: 1, Mode: document.EditFull, Format: root.Format(), Recovery: document.Protected})
	if err != nil {
		t.Fatal(err)
	}
	gui := &guiView{root: uint64(root.ID()), revision: 1, generation: 1}
	created := gui.call(t, qt.CreateEditorCommand, uint64(root.ID()), 0, qt.FullProjection, nil)
	gui.id = created.View
	t.Cleanup(func() { gui.call(t, qt.DisposeViewCommand, 0, 0, 0, nil) })
	if !watchStart() {
		t.Fatal("GUI heartbeat не запущен")
	}
	gui.call(t, qt.BarrierCommand, 0, 0, 0, nil)
	gui.load(t, ctx, directory, root, 0, fixtureBytes, qt.FullProjection)
	t.Logf("initial Full projection: %s", time.Since(stage))
	stage = time.Now()
	gui.call(t, qt.ShowViewCommand, 0, 0, 0, nil)
	gui.call(t, qt.SetSelectionCommand, 0, 0, 0, nil)
	gui.call(t, qt.SetInputCommand, 1, 0, 0, nil)
	controller, err := document.NewDeltaController(7)
	if err != nil {
		t.Fatal(err)
	}
	var samples []float64
	asciiBoundary := func(_ context.Context, piece document.Piece, offset uint64) error {
		if offset > piece.Length || piece.Encoding != document.UTF8 {
			return document.ErrInvalid
		}
		return nil
	}
	for sample := 0; sample < 100; sample++ {
		started := time.Now()
		if !typeCharacter(uint64(gui.id), 'x') {
			t.Fatal("ввод не поставлен в Qt очередь")
		}
		frames := gui.proposal(t)
		if len(frames) != 3 || frames[0].Event.Kind != qt.EditBeginEvent || frames[2].Event.Status != qt.OK {
			t.Fatal("неполное предложение")
		}
		begin := frames[0]
		ctx = worker.WithOperationID(parent, uint64(sample+10))
		a, err := root.PositionAtStoredOffset(ctx, begin.Start)
		if err != nil {
			t.Fatal(err)
		}
		b, err := root.PositionAtStoredOffset(ctx, begin.End)
		if err != nil {
			t.Fatal(err)
		}
		proposal := document.EditProposal{Seq: begin.Event.Arg0, ExpectedRevision: document.Revision(gui.revision), WindowGeneration: gui.generation, LocalRange: document.LocalRange{Start: begin.Start, End: begin.End}, GroupID: begin.GroupID, Origin: document.EditOrigin(begin.Event.Arg1)}
		delta, err := controller.Begin(doc.Snapshot(), resolvedRange{proposal.LocalRange, document.DocRange{Start: a, End: b}, proposal.ExpectedRevision, proposal.WindowGeneration}, proposal)
		if err != nil {
			t.Fatal(err)
		}
		id := uint64(1000 + sample)
		file, err := directory.OpenObject(ctx, platform.ObjectName{Kind: platform.AddObject, ID: id, Generation: 1}, platform.CreateNew)
		if err != nil {
			t.Fatal(err)
		}
		add, err := document.NewStoreBuilder(ctx, pages, file, id, 1, document.AddPiece, document.UTF8)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := source.NewEditPayload(add)
		if err != nil {
			t.Fatal(err)
		}
		if err = payload.Append(ctx, frames[1].Event.Arg1, frames[1].Data); err != nil {
			t.Fatal(err)
		}
		insert, err := payload.Seal(ctx, frames[2].Event.Arg1)
		if err != nil {
			t.Fatal(err)
		}
		if err = file.Close(ctx); err != nil {
			t.Fatal(err)
		}
		root, err = controller.Commit(ctx, delta, doc, root, history, insert, asciiBoundary)
		if err != nil {
			t.Fatal(err)
		}
		gui.revision = uint64(doc.Snapshot().Revision)
		gui.generation++
		gui.root = uint64(root.ID())
		length := make([]byte, 8)
		binary.LittleEndian.PutUint64(length, root.Stats().StoredBytes)
		gui.call(t, qt.AcceptEditCommand, proposal.Seq, gui.root, 0, length)
		if err = controller.Reconcile(gui.generation, proposal.Seq); err != nil {
			t.Fatal(err)
		}
		gui.call(t, qt.SetInputCommand, 1, 0, 0, nil)
		if !paintView(uint64(gui.id)) {
			t.Fatal("отрисовка не поставлена в Qt очередь")
		}
		// Barrier после test driver repaint подтверждает реальную отрисовку.
		gui.call(t, qt.BarrierCommand, 0, 0, 0, nil)
		samples = append(samples, float64(time.Since(started))/float64(time.Millisecond))
	}
	if root.Stats().StoredBytes != fixtureBytes+100 || !doc.Snapshot().Dirty {
		t.Fatal(doc.Snapshot(), root.Stats())
	}
	t.Logf("100 root/native edits: %s", time.Since(stage))
	stage = time.Now()
	early := append([]float64(nil), samples...)
	sort.Float64s(early)
	t.Logf("input p95 %.3f ms; max %.3f ms", early[94], early[99])
	cursor, err := root.PositionAtStoredOffset(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	first, err := root.PositionAtStoredOffset(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	last, err := root.PositionAtStoredOffset(ctx, root.Stats().StoredBytes)
	if err != nil {
		t.Fatal(err)
	}
	logical, err := view.New(view.ViewState{ID: 1, DocumentID: 7, RootID: root.ID(), Revision: doc.Snapshot().Revision, Mode: view.Edit, Projection: view.Full, Cursor: cursor, Viewport: first, Selection: view.Selection{Active: true, Range: document.DocRange{Start: first, End: last}}})
	if err != nil {
		t.Fatal(err)
	}
	before, head := logical.Snapshot(), history.Reference()
	if err = doc.SetMode(document.EditWindowed); err != nil {
		t.Fatal(err)
	}
	if err = logical.SwitchProjection(before.Revision, view.Windowed); err != nil {
		t.Fatal(err)
	}
	gui.load(t, ctx, directory, root, 32<<20, 4096, qt.WindowedProjection)
	gui.call(t, qt.SetSelectionCommand, 0, 4096, 0, nil)
	if err = doc.SetMode(document.EditFull); err != nil {
		t.Fatal(err)
	}
	if err = logical.SwitchProjection(before.Revision, view.Full); err != nil {
		t.Fatal(err)
	}
	gui.load(t, ctx, directory, root, 0, root.Stats().StoredBytes, qt.FullProjection)
	t.Logf("Full/Windowed/Full: %s", time.Since(stage))
	stage = time.Now()
	gui.call(t, qt.SetSelectionCommand, 0, root.Stats().StoredBytes, 0, nil)
	if logical.Snapshot() != before || history.Reference() != head {
		t.Fatal("mode switch изменил logical view/history")
	}
	if err = document.UndoDocument(ctx, doc, history, doc.Snapshot().Revision); err != nil {
		t.Fatal(err)
	}
	undone, err := document.LoadRoot(ctx, pages, history.Snapshot().Root)
	if err != nil {
		t.Fatal(err)
	}
	if undone.Stats().StoredBytes != fixtureBytes+99 || undone.ID() == initial {
		t.Fatal("глобальный undo не выбрал предыдущий root")
	}
	gui.revision = uint64(doc.Snapshot().Revision)
	gui.load(t, ctx, directory, undone, 0, undone.Stats().StoredBytes, qt.FullProjection)
	t.Logf("undo projection: %s", time.Since(stage))
	stage = time.Now()
	if err = document.RedoDocument(ctx, doc, history, doc.Snapshot().Revision); err != nil {
		t.Fatal(err)
	}
	root, err = document.LoadRoot(ctx, pages, history.Snapshot().Root)
	if err != nil {
		t.Fatal(err)
	}
	if root.Stats().StoredBytes != fixtureBytes+100 {
		t.Fatal("redo потерял root")
	}
	gui.revision = uint64(doc.Snapshot().Revision)
	gui.load(t, ctx, directory, root, 0, root.Stats().StoredBytes, qt.FullProjection)
	t.Logf("redo projection: %s", time.Since(stage))
	ordered := append([]float64(nil), samples...)
	sort.Float64s(ordered)
	p95, max := ordered[94], ordered[99]
	metrics := map[string]any{"schema": 1, "scope": "root-native-components", "fixture_bytes": fixtureBytes, "samples_ms": samples, "p95_ms": p95, "max_ms": max, "headless": true, "native_input_validated": false, "cache": "warm; not evicted", "save_find_replace_validated": false}
	metrics["fixture_sha256"] = fmt.Sprintf("%x", sealed.Descriptor().Hash)
	metrics["ui_max_gap_ms"] = maxGuiGapMS()
	metrics["ui_heartbeats"] = heartbeats()
	measurePerformance := os.Getenv("UNIEDIT_MEASURE_NATIVE_APPLY") == "1"
	metrics["performance_enforced"] = measurePerformance
	encoded, err := json.Marshal(metrics)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("UNIEDIT_GO_QT_METRICS=%s", encoded)
	if heartbeats() == 0 || measurePerformance && (p95 > 100 || max > 1000 || maxGuiGapMS() > 1000) {
		t.Fatalf("задержка компонентов p95=%.3f max=%.3f GUI gap=%.3f мс", p95, max, maxGuiGapMS())
	}
	if err = metadata.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = directory.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
