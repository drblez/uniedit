package document

import (
	"context"
	"encoding/binary"
	"sync"
)

// HistorySnapshot — копия устойчивой головы: ID идентифицирует историю, Root —
// текущий immutable root, Revision монотонно растёт и при Undo/Redo. Cursor и
// RedoBranch — ID страниц ветвей (ноль при отсутствии), TransactionID — номер
// правки, DurableSeq — последовательность устойчивых голов, начиная с 1.
type HistorySnapshot struct {
	ID                                            HistoryID
	Root                                          PageRef
	Revision                                      Revision
	Cursor, RedoBranch, TransactionID, DurableSeq uint64
}

// historyState связывает публичный Snapshot с Ref головы, Base исходного root,
// Cursor/Redo страниц ветвей и Previous сильной ссылкой на предыдущую голову.
type historyState struct {
	Snapshot                          HistorySnapshot
	Ref, Base, Cursor, Redo, Previous PageRef
}

// historyEntry хранит Before/After roots, Parent предыдущей записи и номера
// Transaction/Group; объединение группы сохраняет её исходный Before.
type historyEntry struct {
	Before, After, Parent PageRef
	Transaction, Group    uint64
}

// historyDraft удерживает before/after головы для проверки stale при публикации.
type historyDraft struct {
	before historyState
	after  historyState
}

// History хранит в памяти только текущую голову; записи, ветви и cursor на диске.
// Snapshot не ждёт записи/Sync: блокировка берётся только для короткой публикации.
type History struct {
	// mu защищает state/reservation; store заимствуется у физического State owner.
	mu          sync.Mutex
	store       *PageStore
	state       historyState
	reservation *publicationReservation
	// commitUncertain блокирует запись после неизвестного исхода durable Commit.
	commitUncertain bool
}

// putRef записывает ID/checksum ref в 40 байтов dst; размер подтверждает caller.
func putRef(dst []byte, ref PageRef) {
	binary.LittleEndian.PutUint64(dst[:8], ref.ID)
	copy(dst[8:40], ref.Checksum[:])
}

// getRef читает ID/checksum из 40 байтов src без повторной проверки страницы.
func getRef(src []byte) PageRef {
	var ref PageRef
	ref.ID = binary.LittleEndian.Uint64(src[:8])
	copy(ref.Checksum[:], src[8:40])
	return ref
}

// writeHistory дописывает и Sync-ит голову state; только успешный результат
// может публиковаться. Ошибка не разрешает повторять спорную запись или усекать хвост.
func writeHistory(ctx context.Context, s *PageStore, state historyState) (historyState, error) {
	var payload [256]byte
	binary.LittleEndian.PutUint64(payload[:8], uint64(state.Snapshot.ID))
	binary.LittleEndian.PutUint64(payload[8:16], uint64(state.Snapshot.Revision))
	binary.LittleEndian.PutUint64(payload[16:24], state.Snapshot.TransactionID)
	binary.LittleEndian.PutUint64(payload[24:32], state.Snapshot.DurableSeq)
	putRef(payload[32:72], state.Snapshot.Root)
	putRef(payload[72:112], state.Base)
	putRef(payload[112:152], state.Cursor)
	putRef(payload[152:192], state.Redo)
	putRef(payload[192:232], state.Previous)
	ref, err := s.appendPage(ctx, 4, payload[:])
	if err != nil {
		return historyState{}, err
	}
	if err = s.Sync(ctx); err != nil {
		return historyState{}, err
	}
	state.Ref = ref
	state.Snapshot.Cursor = state.Cursor.ID
	state.Snapshot.RedoBranch = state.Redo.ID
	return state, nil
}

// CreateHistory создаёт устойчивую голову history id для base и revision.
// ctx управляет I/O, s заимствуется на срок History; id/revision ненулевые,
// base должен загружаться как Root. Возвращает новую History либо ошибку
// параметров/чтения/записи/Sync; Document автоматически не переключает.
func CreateHistory(ctx context.Context, s *PageStore, id HistoryID, base PageRef, revision Revision) (*History, error) {
	if ctx == nil || s == nil || id == 0 || revision == 0 {
		return nil, ErrInvalid
	}
	if _, err := LoadRoot(ctx, s, base); err != nil {
		return nil, err
	}
	state, err := writeHistory(ctx, s, historyState{Snapshot: HistorySnapshot{ID: id, Root: base, Revision: revision, DurableSeq: 1}, Base: base})
	if err != nil {
		return nil, err
	}
	return &History{store: s, state: state}, nil
}

// LoadHistory загружает голову ref через заимствованный PageStore s под ctx.
// Проверяет схему страницы, base/current roots и связь cursor с текущим root.
// Возвращает History либо ошибку I/O/страниц; файл и Document не изменяет.
func LoadHistory(ctx context.Context, s *PageStore, ref PageRef) (*History, error) {
	if s == nil {
		return nil, ErrInvalid
	}
	page, err := s.readPage(ctx, ref, 4)
	if err != nil {
		return nil, err
	}
	p := page[16:]
	state := historyState{Ref: ref, Snapshot: HistorySnapshot{ID: HistoryID(binary.LittleEndian.Uint64(p[:8])), Revision: Revision(binary.LittleEndian.Uint64(p[8:16])), TransactionID: binary.LittleEndian.Uint64(p[16:24]), DurableSeq: binary.LittleEndian.Uint64(p[24:32]), Root: getRef(p[32:72])}, Base: getRef(p[72:112]), Cursor: getRef(p[112:152]), Redo: getRef(p[152:192]), Previous: getRef(p[192:232])}
	if state.Snapshot.ID == 0 || state.Snapshot.Revision == 0 || state.Snapshot.DurableSeq == 0 {
		return nil, ErrCorruptPage
	}
	if _, err = LoadRoot(ctx, s, state.Snapshot.Root); err != nil {
		return nil, err
	}
	if _, err = LoadRoot(ctx, s, state.Base); err != nil {
		return nil, err
	}
	h := &History{store: s, state: state}
	if state.Cursor.ID != 0 {
		entry, err := h.entry(ctx, state.Cursor)
		if err != nil {
			return nil, err
		}
		if entry.After != state.Snapshot.Root {
			return nil, ErrCorruptPage
		}
	} else if state.Base != state.Snapshot.Root {
		return nil, ErrCorruptPage
	}
	state.Snapshot.Cursor = state.Cursor.ID
	state.Snapshot.RedoBranch = state.Redo.ID
	h.state = state
	return h, nil
}

// Snapshot возвращает согласованную копию текущей головы history без I/O.
// Root/Revision/ветви относятся к одной опубликованной версии, не к viewport.
func (h *History) Snapshot() HistorySnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state.Snapshot
}

// PreviousReference — сильная ссылка на голову перед последним Commit/undo/redo.
func (h *History) PreviousReference() PageRef { return h.current().Previous }

// Reference возвращает PageRef опубликованной устойчивой головы history.
// Заимствованные PageStore и его физический owner должны оставаться доступны.
func (h *History) Reference() PageRef { h.mu.Lock(); defer h.mu.Unlock(); return h.state.Ref }

// current копирует внутреннюю голову под mutex, не удерживая его во время I/O.
func (h *History) current() historyState { h.mu.Lock(); defer h.mu.Unlock(); return h.state }

// entry читает SHA-256-проверенную запись ref, проверяет ссылки на более ранние
// страницы и ненулевые transaction/group до использования цепочки истории.
func (h *History) entry(ctx context.Context, ref PageRef) (historyEntry, error) {
	p, err := h.store.readPage(ctx, ref, 3)
	if err != nil {
		return historyEntry{}, err
	}
	e := historyEntry{Before: getRef(p[16:56]), After: getRef(p[56:96]), Parent: getRef(p[96:136]), Transaction: binary.LittleEndian.Uint64(p[136:144]), Group: binary.LittleEndian.Uint64(p[144:152])}
	if e.Before.ID == 0 || e.After.ID == 0 || e.Transaction == 0 || e.Group == 0 || e.Before.ID >= ref.ID || e.After.ID >= ref.ID || e.Parent.ID >= ref.ID {
		return historyEntry{}, ErrCorruptPage
	}
	return e, nil
}

// prepareCommit проверяет expected/before, готовит запись after и новую голову;
// одинаковая group продолжает предыдущую группу без redo. Пишет/Sync-ит до публикации.
func (h *History) prepareCommit(ctx context.Context, expected Revision, before, after PageRef, group uint64) (historyDraft, error) {
	if ctx == nil || group == 0 {
		return historyDraft{}, ErrInvalid
	}
	state := h.current()
	if state.Snapshot.Revision != expected || state.Snapshot.Root != before {
		return historyDraft{}, ErrStale
	}
	if _, err := LoadRoot(ctx, h.store, after); err != nil {
		return historyDraft{}, err
	}
	nextRevision, err := expected.Next()
	if err != nil {
		return historyDraft{}, err
	}
	nextTransaction, err := Add64(state.Snapshot.TransactionID, 1)
	if err != nil {
		return historyDraft{}, err
	}
	entry := historyEntry{Before: before, After: after, Parent: state.Cursor, Transaction: nextTransaction, Group: group}
	if state.Cursor.ID != 0 && state.Redo.ID == 0 {
		previous, err := h.entry(ctx, state.Cursor)
		if err != nil {
			return historyDraft{}, err
		}
		if previous.Group == group {
			entry.Before = previous.Before
			entry.Parent = previous.Parent
		}
	}
	var payload [136]byte
	putRef(payload[:40], entry.Before)
	putRef(payload[40:80], entry.After)
	putRef(payload[80:120], entry.Parent)
	binary.LittleEndian.PutUint64(payload[120:128], entry.Transaction)
	binary.LittleEndian.PutUint64(payload[128:136], entry.Group)
	ref, err := h.store.appendPage(ctx, 3, payload[:])
	if err != nil {
		return historyDraft{}, err
	}
	next := state
	next.Previous = state.Ref
	next.Cursor = ref
	next.Redo = PageRef{}
	next.Snapshot.Root = after
	next.Snapshot.Revision = nextRevision
	next.Snapshot.TransactionID = nextTransaction
	next.Snapshot.DurableSeq, err = Add64(state.Snapshot.DurableSeq, 1)
	if err != nil {
		return historyDraft{}, err
	}
	next, err = writeHistory(ctx, h.store, next)
	return historyDraft{before: state, after: next}, err
}

// publish атомарно заменяет голову после проверки прежнего ref, ctx и reservation;
// подготовленный дисковый хвост при stale/отказе остаётся непубликованным.
func (h *History) publish(ctx context.Context, draft historyDraft) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.commitUncertain {
		return ErrCommitUncertain
	}
	if h.reservation != nil {
		return ErrBusy
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.state.Ref != draft.before.Ref {
		return ErrStale
	}
	h.state = draft.after
	return nil
}

// Commit фиксирует одну группу group от before к after при ревизии expected.
// ctx управляет подготовкой/Sync, group ненулевой, before должен быть текущим.
// Возвращает ошибки stale/reservation/спорного Commit/страниц/I/O либо nil после
// публикации головы. Document и WAL объединяет PreparedEdit; отдельно этот метод
// обновляет лишь History и сбрасывает redo новой правкой.
func (h *History) Commit(ctx context.Context, expected Revision, before, after PageRef, group uint64) error {
	if err := h.checkWriter(); err != nil {
		return err
	}
	draft, err := h.prepareCommit(ctx, expected, before, after, group)
	if err != nil {
		return err
	}
	return h.publish(ctx, draft)
}

// prepareStep готовит Undo либо Redo с новой монотонной revision и DurableSeq,
// сохраняет Previous и Sync-ит голову без её публикации при отказе.
func (h *History) prepareStep(ctx context.Context, expected Revision, redo bool) (historyDraft, error) {
	if ctx == nil {
		return historyDraft{}, ErrInvalid
	}
	state := h.current()
	if state.Snapshot.Revision != expected {
		return historyDraft{}, ErrStale
	}
	next := state
	var err error
	if redo {
		if state.Redo.ID == 0 {
			return historyDraft{}, ErrInvalid
		}
		page, err := h.store.readPage(ctx, state.Redo, 5)
		if err != nil {
			return historyDraft{}, err
		}
		entryRef := getRef(page[16:56])
		remaining := getRef(page[56:96])
		entry, err := h.entry(ctx, entryRef)
		if err != nil {
			return historyDraft{}, err
		}
		if entry.Before != state.Snapshot.Root || entry.Parent != state.Cursor {
			return historyDraft{}, ErrCorruptPage
		}
		next.Cursor = entryRef
		next.Redo = remaining
		next.Snapshot.Root = entry.After
	} else {
		if state.Cursor.ID == 0 {
			return historyDraft{}, ErrInvalid
		}
		entry, err := h.entry(ctx, state.Cursor)
		if err != nil {
			return historyDraft{}, err
		}
		if entry.After != state.Snapshot.Root {
			return historyDraft{}, ErrCorruptPage
		}
		var payload [80]byte
		putRef(payload[:40], state.Cursor)
		putRef(payload[40:80], state.Redo)
		redoRef, err := h.store.appendPage(ctx, 5, payload[:])
		if err != nil {
			return historyDraft{}, err
		}
		next.Redo = redoRef
		next.Cursor = entry.Parent
		next.Snapshot.Root = entry.Before
	}
	next.Snapshot.Revision, err = expected.Next()
	if err != nil {
		return historyDraft{}, err
	}
	next.Snapshot.DurableSeq, err = Add64(state.Snapshot.DurableSeq, 1)
	if err != nil {
		return historyDraft{}, err
	}
	next.Previous = state.Ref
	next, err = writeHistory(ctx, h.store, next)
	return historyDraft{before: state, after: next}, err
}

// Undo переводит голову на Before последней группы при текущем expected.
// ctx задаёт отмену/I/O. Возвращает ErrInvalid без группы, stale/Busy/
// CommitUncertain, ошибку диска либо nil; revision увеличивается, не откатывается.
// Не обновляет Document/native проекцию автоматически.
func (h *History) Undo(ctx context.Context, expected Revision) error {
	if err := h.checkWriter(); err != nil {
		return err
	}
	draft, err := h.prepareStep(ctx, expected, false)
	if err != nil {
		return err
	}
	return h.publish(ctx, draft)
}

// Redo повторяет одну сохранённую ветвь при текущем expected под ctx.
// Возвращает ErrInvalid без redo, stale/Busy/CommitUncertain, ошибку диска
// либо nil после Sync/публикации новой головы; Document обновляет caller.
func (h *History) Redo(ctx context.Context, expected Revision) error {
	if err := h.checkWriter(); err != nil {
		return err
	}
	draft, err := h.prepareStep(ctx, expected, true)
	if err != nil {
		return err
	}
	return h.publish(ctx, draft)
}

// checkWriter запрещает запись при reservation или неподтверждённом Commit.
func (h *History) checkWriter() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.commitUncertain {
		return ErrCommitUncertain
	}
	if h.reservation != nil {
		return ErrBusy
	}
	return nil
}

// NextGroupID выбирает новый ID группы после последней принятой группы/transaction.
// ctx управляет чтением metadata; caller сериализует подготовку с публикацией
// мутации либо проверяет прежнюю revision при Commit. Возвращает checked uint64
// ID или ошибку I/O/переполнения. ID не зависит от native view/seq и переживает
// пересоздание проекции, Undo/Redo и восстановление сеанса.
func (h *History) NextGroupID(ctx context.Context) (uint64, error) {
	if ctx == nil {
		return 0, ErrInvalid
	}
	state := h.current()
	latest := state.Snapshot.TransactionID
	if state.Cursor.ID != 0 {
		entry, err := h.entry(ctx, state.Cursor)
		if err != nil {
			return 0, err
		}
		latest = max(latest, entry.Group)
	}
	return Add64(latest, 1)
}
