package session

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// RecoveryWaiter подтверждает Wait(ctx) физическое завершение прежнего
// владельца файлов; ошибка запрещает recovery/удаление, отмена не равна выходу.
type RecoveryWaiter interface{ Wait(context.Context) error }

// RecoveryProgress сообщает Phase, при необходимости StoreID/Generation
// и Done/Total в единицах фазы (байты или WAL sequence); TotalKnown
// отличает точный итог от неизвестного.
type RecoveryProgress struct {
	Phase                            string
	StoreID, Generation, Done, Total uint64
	TotalKnown                       bool
}

// RecoveryInput связывает DocumentID/Generation с readonly checkpoint
// и отдельными draft файлами. Open открывает sealed stores, Owner подтверждает
// Wait прежнего writer, Progress может прервать восстановление ошибкой.
type RecoveryInput struct {
	DocumentID document.DocumentID
	Generation uint64
	// Metadata/WAL старого поколения только читаются. Draft/Marks/Queue — три
	// отдельных новых собственных файла; их удаление не выполняется этим API.
	Metadata, WAL, Draft, Marks, Queue document.PageBackend
	// Catalogue — checkpoint head при создании WAL Base, не поздний draft index.
	Catalogue document.PageRef
	Open      StoreOpener
	Owner     RecoveryWaiter
	Progress  func(RecoveryProgress) error
}

// RecoveryResult содержит проверенные Pages/Root/History/Catalogue,
// исход Replay, статистику Copy и число VerifiedPages. Ненулевой результат
// с ошибкой — только проверенный префикс для обследования, не Ready.
type RecoveryResult struct {
	Pages         *document.PageStore
	Root          *document.Root
	History       *document.History
	Catalogue     *document.StoreCatalogue
	Replay        ReplayResult
	Copy          document.MetadataCopy
	VerifiedPages uint64
}

// recoverySink проверяет draft catalogue и граф каждой WAL-транзакции до смены восстановленных голов.
type recoverySink struct {
	current  *RecoveryResult
	graph    *document.GraphVerifier
	expected WALBase
	open     StoreOpener
	draft    *document.StoreCatalogue
	record   WALRecord
	pending  bool
	progress func(RecoveryProgress) error
}

// BeginBase сверяет base с ожидаемым checkpoint s под ctx. Возвращает
// ошибку отмены либо ErrWALCorrupt; состояние документа не публикует.
func (s *recoverySink) BeginBase(ctx context.Context, base WALBase) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if base != s.expected {
		return ErrWALCorrupt
	}
	return nil
}

// Begin проверяет record.BeforeRoot под ctx и начинает один draft catalogue.
// Возвращает ошибку отмены/порядка WAL, не меняя подтверждённые головы.
func (s *recoverySink) Begin(ctx context.Context, record WALRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.pending || record.BeforeRoot != s.current.Root.Reference() {
		return ErrWALCorrupt
	}
	s.record = record
	s.draft = s.current.Catalogue
	s.pending = true
	return nil
}

// Store проверяет frame, полный hash raw store и добавляет seal в draft
// под ctx. Возвращает ошибку схемы/версии/графа/I/O/прогресса без публикации.
func (s *recoverySink) Store(ctx context.Context, frame WALStore) error {
	if !s.pending {
		return ErrWALCorrupt
	}
	descriptor, err := document.LoadStoreDescriptor(ctx, s.current.Pages, frame.Seal)
	if err != nil {
		return err
	}
	if descriptor.ID != frame.ID || descriptor.Generation != frame.Generation || descriptor.Kind != frame.Kind {
		return ErrWALCorrupt
	}
	if existing, err := s.draft.Lookup(ctx, frame.ID, frame.Generation); err == nil {
		if existing != descriptor {
			return ErrWALCorrupt
		}
		return nil
	} else if !errors.Is(err, document.ErrStoreNotFound) {
		return err
	}
	resolver := CatalogueResolver{Pages: s.current.Pages, Catalogue: s.draft, Open: s.open}
	if err = resolver.verifyDescriptor(ctx, descriptor, func(progress StoreVerification) error {
		if s.progress == nil {
			return nil
		}
		return s.progress(RecoveryProgress{Phase: "RawStore", StoreID: progress.StoreID, Generation: progress.Generation, Done: progress.Bytes, Total: progress.Total, TotalKnown: true})
	}); err != nil {
		return err
	}

	next, err := s.draft.Put(ctx, frame.Seal)
	if err != nil {
		return err
	}
	s.draft = next
	return nil
}

// recoverySeeds выдаёт сильные root/history/catalogue ссылки для дискового GraphVerifier.
func recoverySeeds(root *document.Root, history *document.History, catalogue *document.StoreCatalogue) func(context.Context, func(document.RetainedPage) error) error {
	return func(ctx context.Context, visit func(document.RetainedPage) error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, item := range []document.RetainedPage{{Ref: root.Reference(), Kind: document.RootPage}, {Ref: history.Reference(), Kind: document.HistoryPage}, {Ref: catalogue.Reference(), Kind: document.CataloguePage}} {
			if err := visit(item); err != nil {
				return err
			}
		}
		return nil
	}
}

// Commit проверяет record, общую историю и достижимый граф под ctx.
// Возвращает ошибку WAL/I/O/прогресса; только успех меняет головы recovery s.
func (s *recoverySink) Commit(ctx context.Context, record WALRecord) error {
	if !s.pending || record != s.record {
		return ErrWALCorrupt
	}
	root, err := document.LoadRoot(ctx, s.current.Pages, record.AfterRoot)
	if err != nil {
		return err
	}
	history, err := document.LoadHistory(ctx, s.current.Pages, record.History)
	if err != nil {
		return err
	}
	before, after := s.current.History.Snapshot(), history.Snapshot()
	revision, err := before.Revision.Next()
	if err != nil {
		return err
	}
	if after.ID != before.ID || after.Root != root.Reference() || after.Revision != revision || after.Revision != record.Revision || after.DurableSeq != record.Sequence || after.Cursor != record.HistoryCursor || history.PreviousReference() != s.current.History.Reference() {
		return ErrWALCorrupt
	}
	if err = s.graph.Validate(ctx, recoverySeeds(root, history, s.draft), s.draft.ResolvePiece); err != nil {
		return err
	}
	if s.progress != nil {
		if err = s.progress(RecoveryProgress{Phase: "WALReplay", Done: record.Sequence - s.expected.Sequence}); err != nil {
			return err
		}
	}
	s.current.Root = root
	s.current.History = history
	s.current.Catalogue = s.draft
	s.current.VerifiedPages = s.graph.VerifiedPages()
	s.pending = false
	s.draft = nil
	return nil
}

// Abort забывает pending draft s без изменения подтверждённых голов.
// Контекст не нужен: операция не выполняет I/O и всегда возвращает nil.
func (s *recoverySink) Abort(context.Context) error { s.pending = false; s.draft = nil; return nil }

// RecoverRootHistory создаёт отдельный disk draft после подтверждённого Wait.
// Ни Metadata/WAL, ни raw stores, ни пользовательский файл не записываются.
// Ненулевой result с ошибкой — проверенный prefix для отдельного обследования,
// не Ready/Saved. Manifest/смена поколения выполняются caller только после проверки;
// никаких удаления старых файлов, авто-retry или выбора по mtime здесь нет.
func RecoverRootHistory(ctx context.Context, input RecoveryInput) (result *RecoveryResult, failure error) {
	if ctx == nil || input.DocumentID == 0 || input.Generation == 0 || input.Metadata == nil || input.WAL == nil || input.Draft == nil || input.Marks == nil || input.Queue == nil || input.Open == nil || input.Owner == nil || !validRef(input.Catalogue) {
		return nil, document.ErrInvalid
	}
	if err := input.Owner.Wait(ctx); err != nil {
		return nil, err
	}
	var header [walHeaderBytes]byte
	if err := readWALExact(ctx, input.WAL, header[:], 0); err != nil {
		return nil, err
	}
	base, err := decodeWALHeader(header[:])
	if err != nil {
		return nil, err
	}
	if base.DocumentID != input.DocumentID || base.Generation != input.Generation {
		return nil, ErrWALCorrupt
	}
	original, err := document.OpenRecoveryPageStore(ctx, input.Metadata, 16<<10)
	if err != nil {
		return nil, err
	}
	copied, err := original.CloneRecoveryPages(ctx, input.Draft, func(done, total uint64) error {
		if input.Progress == nil {
			return nil
		}
		return input.Progress(RecoveryProgress{Phase: "MetadataCopy", Done: done, Total: total, TotalKnown: true})
	})
	if err != nil {
		return nil, err
	}
	pages, err := document.OpenPageStore(ctx, input.Draft, 16<<10)
	if err != nil {
		return nil, err
	}
	root, err := document.LoadRoot(ctx, pages, base.Root)
	if err != nil {
		return nil, err
	}
	history, err := document.LoadHistory(ctx, pages, base.History)
	if err != nil {
		return nil, err
	}
	if history.Snapshot().Root != root.Reference() || history.Snapshot().Revision != base.Revision || history.Snapshot().DurableSeq != base.Sequence {
		return nil, ErrWALCorrupt
	}
	catalogue, err := document.LoadStoreCatalogue(ctx, pages, input.Catalogue)
	if err != nil {
		return nil, err
	}
	if catalogue.DocumentID() != input.DocumentID {
		return nil, ErrWALCorrupt
	}
	resolver := CatalogueResolver{Pages: pages, Catalogue: catalogue, Open: input.Open}
	if err = resolver.VerifyAll(ctx, func(value StoreVerification) error {
		if input.Progress == nil {
			return nil
		}
		return input.Progress(RecoveryProgress{Phase: "RawStore", StoreID: value.StoreID, Generation: value.Generation, Done: value.Bytes, Total: value.Total, TotalKnown: true})
	}); err != nil {
		return nil, err
	}
	graph, err := document.NewGraphVerifier(ctx, pages, input.Marks, input.Queue)
	if err != nil {
		return nil, err
	}
	if err = graph.Validate(ctx, recoverySeeds(root, history, catalogue), catalogue.ResolvePiece); err != nil {
		return nil, err
	}
	result = &RecoveryResult{Pages: pages, Root: root, History: history, Catalogue: catalogue, Copy: copied, VerifiedPages: graph.VerifiedPages()}
	sink := &recoverySink{current: result, graph: graph, expected: base, open: input.Open, progress: input.Progress}
	result.Replay, err = ReplayWAL(ctx, input.WAL, sink)
	// Abort обычного parser draft не освобождает physical I/O owner и не удаляет
	// спорные файлы. Commit error оставляет current prefix и отдельный uncertain flag.
	if sink.pending {
		err = errors.Join(err, sink.Abort(ctx))
	}
	return result, err
}
