package app

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopInitialize — внутреннее задание до CLI, не номер native действия.
const desktopInitialize uint64 = 1 << 63

// errSessionDiscarded исключает явно отвергнутый безымянный буфер из счётчика восстановленных.
var errSessionDiscarded = errors.New("безымянный буфер отброшен пользователем")

// initializeSession получает OS lock до чтения registry и восстанавливает только
// явно выбранные им checkpoints. Повреждённая вкладка не мешает другим записям.
func (o *desktopOwner) initializeSession(ctx context.Context) (DesktopEvent, error) {
	lease, err := o.reserve(ctx, false)
	if err != nil {
		return DesktopEvent{}, err
	}
	lease.Release()
	if err = o.stateDirectory(ctx); err != nil {
		return DesktopEvent{}, err
	}
	if o.styles == nil {
		o.styles = newDesktopStyles(o.running, o, o.styleResults)
	}
	var restored uint64
	var active document.DocumentID
	var activeOrder uint64
	bindings := map[document.DocumentID]uint64{}
	ids := make([]document.DocumentID, 0, len(o.restoreEntries))
	for id := range o.restoreEntries {
		ids = append(ids, id)
		if uint64(id) > o.index.next {
			o.index.next = uint64(id)
		}
	}
	// Старые версии могли оставлять несколько записей одного файла. Сначала
	// восстанавливаем последнюю; старые clean/Discard записи больше не воскрешаются.
	sort.Slice(ids, func(i, j int) bool { return o.restoreOrder[ids[i]] > o.restoreOrder[ids[j]] })
	for _, id := range ids {
		entry := o.restoreEntries[id]
		if uint64(id) > o.index.next {
			o.index.next = uint64(id)
		}
		if entry.Closed {
			continue
		}
		if err = o.restoreRecord(ctx, entry); err != nil {
			if !errors.Is(err, errSessionDiscarded) {
				// Причина пишется в журнал: строка состояния её не показывает, а частично
				// восстановленный документ может сохранить лишний native-вид.
				o.log.Warn("восстановление документа", "document", uint64(id), "error", desktopLogError(err))
				_, noticeErr := o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Один документ сеанса не восстановлен: его данные сохранены для обследования."))
				if noticeErr != nil {
					return DesktopEvent{}, noticeErr
				}
				continue
			}
		}
		actual := o.restoreDocument
		if o.records[actual] == nil {
			continue
		}
		if o.restoreOrder[id] > bindings[actual] {
			bindings[actual] = o.restoreOrder[id]
		}
		if entry.Active && o.restoreOrder[id] > activeOrder {
			active, activeOrder = actual, o.restoreOrder[id]
		}
	}
	restored = uint64(len(bindings))
	if err = o.restoreTabOrder(ctx, bindings); err != nil {
		return DesktopEvent{}, err
	}
	// Создание следующей вкладки меняет currentWidget. Активную выбираем после
	// восстановления всех вкладок, а не внутри обхода map в случайном порядке.
	if r := o.records[active]; r != nil {
		o.active = active
		if _, err = o.client.Call(ctx, o.request(r, qt.ShowViewCommand), nil); err != nil {
			return DesktopEvent{}, err
		}
	}
	if err = o.initializeExports(ctx); err != nil {
		return DesktopEvent{}, err
	}
	if restored == 0 {
		return DesktopEvent{Kind: "Initialized"}, nil
	}
	return DesktopEvent{Kind: "Restored", Bytes: restored}, nil
}

// checkpointRecord пишет новый immutable manifest перед durable записью выбора.
// Старые manifests сохраняются, включая неизвестный результат публикации.
func (o *desktopOwner) checkpointRecord(ctx context.Context, r *desktopRecord, closed bool) error {
	e := r.editor
	if o.registry == nil {
		return nil
	}
	if e == nil {
		return o.checkpointBrowse(ctx, r, closed)
	}
	if err := e.Log.Sync(ctx); err != nil {
		return err
	}
	if e.checkpoint == math.MaxUint64 {
		return document.ErrOverflow
	}
	next := e.checkpoint + 1
	backend, err := o.state.CreateObject(ctx, platform.ObjectName{Kind: platform.SessionObject, ID: next, Generation: e.Generation})
	if err != nil {
		return fmt.Errorf("создание manifest: %w", err)
	}
	_, err = e.Generations.Capture()
	if err != nil {
		return fmt.Errorf("снимок поколения: %w", err)
	}
	state := session.SessionDocument{Document: e.Document.Snapshot(), Root: e.Root.Reference(), History: e.History.Reference(), SavedRoot: e.savedRoot, Catalogue: e.Catalogue.Reference(), SavedFormat: e.savedFormat, RecoveryGeneration: e.Generation, WALID: uint64(e.Document.Snapshot().ID), DurableSequence: e.Log.Snapshot().DurableSequence, Source: e.Expected, View: e.View.Snapshot()}
	previous, err := o.state.Object(platform.ObjectName{Kind: platform.SessionObject, ID: e.checkpoint, Generation: e.Generation}, false)
	if err != nil {
		return err
	}
	if next > math.MaxUint64-2 {
		return document.ErrOverflow
	}
	spool, err := o.state.CreateObject(ctx, platform.ObjectName{Kind: platform.TemporaryObject, ID: next + 2, Generation: e.Generation})
	if err != nil {
		return err
	}
	if err = rewriteEditorManifest(ctx, previous, backend, spool, state, e.SourcePath, e.Document.IsReadOnly(), o.wrapped[state.Document.ID], recordPreferences(r), r.pendingSave); err != nil {
		return fmt.Errorf("запись manifest: %w", err)
	}
	if err = o.state.Sync(ctx); err != nil {
		return err
	}
	if err = o.registry.Append(ctx, session.RegistryEntry{DocumentID: state.Document.ID, Generation: e.Generation, Checkpoint: next, Closed: closed, Discard: r.discard, Active: o.active == state.Document.ID}); err != nil {
		return err
	}
	e.checkpoint = next
	return nil
}

// sessionReader принимает metadata одного typed manifest, не текст документа.
type desktopSessionReader struct {
	ui           desktopViewPreferences    // ui хранит совместимое визуальное расширение.
	uiData       [24]byte                  // uiData собирается без неограниченного JSON.
	uiUsed       uint64                    // uiUsed контролирует последовательность порций.
	pending      platform.ObjectName       // pending указывает на сохранённый журнал публикации, не результат.
	pendingBytes [16]byte                  // pendingBytes собирает фиксированное поле до Commit.
	pendingUsed  uint64                    // pendingUsed проверяет последовательность порций расширения.
	state        session.SessionDocument   // state публикуется только CommitDocument после проверки decoder.
	preferences  session.BufferPreferences // preferences хранит readonly отдельно от root режима.
	path         strings.Builder           // path собирается порциями; это одно имя, не документ.
	committed    bool                      // committed исключает неоднозначный многодокументный checkpoint.
	rejected     bool                      // rejected запрещает использовать ошибочный элемент как выбранную версию.
}

// BeginDocument сбрасывает path перед единственной записью checkpoint.
func (s *desktopSessionReader) BeginDocument(ctx context.Context, id uint64) error {
	if s.committed {
		return document.ErrInvalid
	}
	s.path.Reset()
	return ctx.Err()
}

// Field принимает только source path; прочие поля проверяет session decoder.
func (s *desktopSessionReader) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	if tag == viewPreferencesField {
		if offset != s.uiUsed || offset > 24 || uint64(len(data)) > 24-offset {
			return session.ErrManifestCorrupt
		}
		copy(s.uiData[offset:], data)
		s.uiUsed += uint64(len(data))
		if last {
			if s.uiUsed != 24 {
				return session.ErrManifestCorrupt
			}
			var err error
			s.ui, err = decodeViewPreferences(s.uiData[:])
			if err != nil {
				return err
			}
		}
	}
	if tag == pendingSaveField {
		if offset != s.pendingUsed || uint64(len(data)) > 16-offset {
			return session.ErrManifestCorrupt
		}
		copy(s.pendingBytes[offset:], data)
		s.pendingUsed += uint64(len(data))
		if last {
			if s.pendingUsed != 16 {
				return session.ErrManifestCorrupt
			}
			s.pending = platform.ObjectName{Kind: platform.SaveObject, ID: binary.LittleEndian.Uint64(s.pendingBytes[:8]), Generation: binary.LittleEndian.Uint64(s.pendingBytes[8:])}
			if s.pending.ID == 0 || s.pending.Generation == 0 {
				return session.ErrManifestCorrupt
			}
		}
	}
	if tag == session.SessionSourcePathField {
		if s.path.Len() > qt.MaxPayloadBytes-len(data) {
			return worker.ErrNoMemory
		}
		_, _ = s.path.Write(data)
	}
	return ctx.Err()
}

// CommitDocument получает уже проверенные ссылки, preferences и координаты.
func (s *desktopSessionReader) CommitDocument(ctx context.Context, state session.SessionDocument, p session.BufferPreferences) error {
	s.state = state
	s.preferences = p
	s.committed = true
	return ctx.Err()
}

// RejectDocument сохраняет локальный отказ, не переписывая damaged manifest.
func (s *desktopSessionReader) RejectDocument(ctx context.Context, id uint64, cause error) error {
	s.rejected = true
	return ctx.Err()
}

// readCheckpoint требует ровно один полный элемент и завершённую seal.
func (o *desktopOwner) readCheckpoint(ctx context.Context, generation, id uint64) (*desktopSessionReader, error) {
	backend, err := o.state.Object(platform.ObjectName{Kind: platform.SessionObject, ID: id, Generation: generation}, false)
	if err != nil {
		return nil, err
	}
	sink := &desktopSessionReader{}
	result, err := session.ReadSession(ctx, backend, sink, nil)
	if err != nil {
		return nil, err
	}
	if !result.Complete || !sink.committed || sink.rejected {
		return nil, session.ErrManifestCorrupt
	}
	return sink, nil
}

// lockedSessionProof допускается только после эксклюзивного OS lock: прежний
// State owner больше не удерживает файл registry. Сам факт наличия имени не proof.
type lockedSessionProof struct{}

// Wait не создаёт ложного Wait нового pool; lock был получен в initializeSession.
func (lockedSessionProof) Wait(ctx context.Context) error { return ctx.Err() }

// restoreRecord проверяет старый WAL и все raw stores, затем создаёт новый root
// metadata/WAL namespace. Старые файлы не усекутся даже при повреждённом хвосте.
func (o *desktopOwner) restoreRecord(ctx context.Context, entry session.RegistryEntry) error {
	o.restoreDocument = entry.DocumentID
	checkpoint, err := o.readCheckpoint(ctx, entry.Generation, entry.Checkpoint)
	if err != nil {
		return err
	}
	if checkpoint.state.SourceRoot {
		return o.restoreBrowse(ctx, entry, checkpoint)
	}
	initial, err := o.readCheckpoint(ctx, entry.Generation, 1)
	if err != nil {
		return err
	}
	saved := checkpoint.state
	if saved.Document.ID != entry.DocumentID || initial.state.Document.ID != entry.DocumentID {
		return session.ErrManifestCorrupt
	}
	if entry.Discard {
		if saved.Document.SourceID == 0 {
			o.restoreDocument = 0
			entry.Closed, entry.Active = true, false
			if err = o.registry.Append(ctx, entry); err != nil {
				return err
			}
			return errSessionDiscarded
		}
		opened, openErr := o.open(ctx, desktopJob{path: checkpoint.path.String(), format: &saved.Document.Format, wrapOnOpen: checkpoint.preferences.WordWrap, readOnlyOnOpen: checkpoint.preferences.ReadOnly})
		if openErr != nil {
			return openErr
		}
		if opened.Kind != "Opened" && opened.Kind != "Activated" {
			return ErrInvalid
		}
		o.restoreDocument = opened.DocumentID
		if r := o.records[opened.DocumentID]; r != nil && opened.Kind == "Opened" {
			if err = o.applyViewPreferences(ctx, r, checkpoint.ui); err != nil {
				return err
			}
			if entry.Active {
				o.active = opened.DocumentID
			}
			if err = o.checkpointRecord(ctx, r, false); err != nil {
				return err
			}
		}
		// Новый автономный checkpoint уже опубликован. Только теперь исключаем
		// отвергнутую запись: иначе закрытие новой вкладки воскрешало старую.
		entry.Closed, entry.Active = true, false
		return o.registry.Append(ctx, entry)
	}
	if o.namespace == math.MaxUint64 {
		return document.ErrOverflow
	}
	o.namespace++
	next := o.namespace
	open := RemoteEditStorage{Directory: o.state, Pool: o.pool}
	metadata, err := o.state.Object(platform.ObjectName{Kind: platform.RootObject, ID: uint64(entry.DocumentID), Generation: entry.Generation}, false)
	if err != nil {
		return err
	}
	wal, err := o.state.Object(platform.ObjectName{Kind: platform.WALObject, ID: saved.WALID, Generation: entry.Generation}, false)
	if err != nil {
		return err
	}
	draft, err := o.state.CreateObject(ctx, platform.ObjectName{Kind: platform.RootObject, ID: uint64(entry.DocumentID), Generation: next})
	if err != nil {
		return err
	}
	marks, err := o.state.CreateObject(ctx, platform.ObjectName{Kind: platform.TemporaryObject, ID: 1, Generation: next})
	if err != nil {
		return err
	}
	queue, err := o.state.CreateObject(ctx, platform.ObjectName{Kind: platform.TemporaryObject, ID: 2, Generation: next})
	if err != nil {
		return err
	}
	recovered, recoveryErr := session.RecoverRootHistory(ctx, session.RecoveryInput{DocumentID: entry.DocumentID, Generation: entry.Generation, Metadata: metadata, WAL: wal, Draft: draft, Marks: marks, Queue: queue, Catalogue: initial.state.Catalogue, Open: open.OpenStore, Owner: lockedSessionProof{}})
	if recovered == nil {
		return recoveryErr
	}
	if recoveryErr != nil && !errors.Is(recoveryErr, session.ErrWALTruncated) {
		return recoveryErr
	}
	if recoveryErr != nil {
		choice, _, promptErr := o.prompt(ctx, nil, 9, "Журнал содержит неполный хвост. Восстановить проверенный префикс отдельной копией? Исходные данные будут сохранены.")
		if promptErr != nil {
			return promptErr
		}
		if choice != 1 {
			return context.Canceled
		}
	}
	root, history, catalogue := recovered.Root, recovered.History, recovered.Catalogue
	savedRoot, err := document.LoadRoot(ctx, recovered.Pages, saved.SavedRoot)
	if err != nil {
		return err
	}
	state := saved.Document
	state.RootID = root.ID()
	state.HistoryID = history.Snapshot().ID
	state.Revision = history.Snapshot().Revision
	state.Mode = document.EditWindowed
	state.Recovery = document.Protected
	state.Format = root.Format()
	state.Dirty = root.Reference() != saved.SavedRoot || root.Format() != saved.SavedFormat
	detached := false
	if existing := o.index.DocumentForIdentity(saved.Source.Identity); state.SourceID != 0 && existing != 0 {
		if !state.Dirty && checkpoint.pending.ID == 0 {
			entry.Closed, entry.Active = true, false
			if err = o.registry.Append(ctx, entry); err != nil {
				return err
			}
			o.restoreDocument = existing
			return errSessionDiscarded
		}
		// Неподтверждённый результат старой копии не удаляется при дедупликации:
		// WAL уже восстановлен, dirty данные становятся независимым Save As буфером.
		state.SourceID = 0
		saved.Source = source.SourceVersion{}
		checkpoint.path.Reset()
		detached = true
	}
	doc, err := document.RestoreDocument(state, savedRoot.ID(), saved.SavedFormat, checkpoint.preferences.ReadOnly)
	if err != nil {
		return err
	}
	first, err := root.PositionAtStoredOffset(ctx, 0)
	if err != nil {
		return err
	}
	v := saved.View
	if v.RootID != root.ID() {
		v.Cursor = first
		v.Viewport = first
		v.Selection = view.Selection{}
	}
	v.RootID = root.ID()
	v.Revision = state.Revision
	v.Mode = view.Edit
	v.Projection = view.Windowed
	model, err := view.New(v)
	if err != nil {
		return err
	}
	walFile, err := o.state.CreateObject(ctx, platform.ObjectName{Kind: platform.WALObject, ID: uint64(entry.DocumentID), Generation: next})
	if err != nil {
		return err
	}
	log, err := session.CreateWAL(ctx, walFile, session.WALBase{DocumentID: entry.DocumentID, Generation: next, Sequence: history.Snapshot().DurableSeq, Revision: state.Revision, Root: root.Reference(), History: history.Reference()}, nil)
	if err != nil {
		return err
	}
	heads := session.GenerationHeads{Root: root.Reference(), History: history.Reference(), Catalogue: catalogue.Reference(), SavedRoot: saved.SavedRoot, Revision: state.Revision, Sequence: log.Snapshot().CommittedSequence}
	generations, err := session.NewGenerations(entry.DocumentID, next, heads, recovered.Pages, open)
	if err != nil {
		return err
	}
	editor := &Editor{Document: doc, Root: root, History: history, Pages: recovered.Pages, Catalogue: catalogue, Log: log, Generations: generations, View: model, Generation: next, SourcePath: checkpoint.path.String(), Expected: saved.Source, storage: open, nextStore: 1, savedRoot: saved.SavedRoot, savedFormat: saved.SavedFormat, checkpoint: 1}
	manifest, err := o.state.CreateObject(ctx, platform.ObjectName{Kind: platform.SessionObject, ID: 1, Generation: next})
	if err != nil {
		return err
	}
	saved.Document = state
	saved.Root = root.Reference()
	saved.History = history.Reference()
	saved.Catalogue = catalogue.Reference()
	saved.RecoveryGeneration = next
	saved.WALID = uint64(entry.DocumentID)
	saved.DurableSequence = log.Snapshot().DurableSequence
	saved.View = v
	previous, err := o.state.Object(platform.ObjectName{Kind: platform.SessionObject, ID: entry.Checkpoint, Generation: entry.Generation}, false)
	if err != nil {
		return err
	}
	spool, err := o.state.CreateObject(ctx, platform.ObjectName{Kind: platform.TemporaryObject, ID: 3, Generation: next})
	if err != nil {
		return err
	}
	if err = rewriteEditorManifest(ctx, previous, manifest, spool, saved, editor.SourcePath, doc.IsReadOnly(), checkpoint.preferences.WordWrap, checkpoint.ui, checkpoint.pending); err != nil {
		return err
	}
	file := source.FileSource{ID: state.SourceID, Path: editor.SourcePath, CanonicalPath: editor.SourcePath, Version: editor.Expected}
	if file.ID != 0 {
		if err = o.index.RebindSource(state.ID, file); err != nil {
			return err
		}
		if file.ID > o.index.next {
			o.index.next = file.ID
		}
	}
	ack, err := o.client.Call(ctx, qt.Request{Kind: qt.CreateBrowseCommand, DocumentID: uint64(state.ID), ExpectedRevision: uint64(state.Revision), WindowGeneration: 1, Arg0: uint64(state.RootID)}, nil)
	if ack.View == 0 {
		return errors.Join(err, ErrInvalid)
	}
	r := &desktopRecord{xOffset: checkpoint.ui.XOffset, zoom: checkpoint.ui.Zoom, pendingSave: checkpoint.pending, source: &OpenedSource{Document: doc, Source: file, View: model, ReadOnlyRequested: doc.IsReadOnly()}, handle: ack.View, generation: 1, revision: uint64(state.Revision), root: state.RootID, editor: editor}
	o.records[state.ID] = r
	if checkpoint.preferences.WordWrap {
		if o.wrapped == nil {
			o.wrapped = make(map[document.DocumentID]bool)
		}
		o.wrapped[state.ID] = true
	}
	o.protection.add(log, doc)
	if err != nil {
		return err
	}
	if err = o.checkpointRecord(ctx, r, false); err != nil {
		return err
	}
	if err = o.installEditor(ctx, r); err != nil {
		return err
	}
	if checkpoint.preferences.WordWrap {
		request := o.request(r, qt.WrapCommand)
		request.Arg0 = 1
		if _, err = o.client.Call(ctx, request, nil); err != nil {
			return err
		}
	}
	if err = o.applyViewPreferences(ctx, r, checkpoint.ui); err != nil {
		return err
	}
	if detached {
		if _, err = o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Старая несохранённая копия открытого файла восстановлена отдельным безымянным буфером. Сохраните её под другим именем либо закройте.")); err != nil {
			return err
		}
	}
	if checkpoint.pending.ID != 0 {
		if _, err = o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Сохранение прежнего сеанса требует обследования. Журнал и участники сохранены; повторная публикация заблокирована. Текст и экспорт выделения доступны.")); err != nil {
			return err
		}
	}
	if entry.Active {
		o.active = state.ID
		_, err = o.client.Call(ctx, o.request(r, qt.ShowViewCommand), nil)
	}
	return err
}
