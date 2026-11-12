package app

import (
	"context"
	"errors"
	"math"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// errUTF16Tail означает правку, после которой нечётный последний байт UTF-16
// оказался бы не в конце документа.
var errUTF16Tail = errors.New("неполная единица UTF-16 не в конце документа")

// EditStorage — private objects одного recovery generation. Реализация файловых
// методов принадлежит State worker; один object не означает постоянно открытый fd.
type EditStorage interface {
	// Create создаёт no-clobber объект имени с барьерами данных/имени в пределах context;
	// возвращает backend или ошибку, сохраняя владельца неподтверждённых handles.
	Create(context.Context, platform.ObjectName) (document.PageBackend, error)
	// OpenStore получает read-only capability по descriptor в пределах context;
	// caller закрывает ненулевой StoreFile при любом результате, включая ошибку.
	OpenStore(context.Context, document.StoreDescriptor) (session.StoreFile, error)
	// SyncNames подтверждает долговечность имён либо возвращает ошибку context/I/O.
	SyncNames(context.Context) error
	// Wait подтверждает выход физических владельцев в пределах context;
	// ошибка не разрешает удаление объектов или замещающий I/O.
	Wait(context.Context) error
}

// EditorOptions задаёт неизменяемые условия подготовки защищённого редактора.
// Поколение выбирается caller и создаётся no-clobber; источник не перезаписывается.
type EditorOptions struct {
	// Generation — ненулевой уникальный namespace служебных объектов документа.
	Generation uint64
	// SourcePath — абсолютное имя исходника; пусто только для нового буфера.
	SourcePath string
	// Expected — наблюдаемая версия источника; нулевая для пустого нового документа.
	Expected source.SourceVersion
	// ReadOnly запрещает пользовательские мутации и Save независимо от режима буфера.
	ReadOnly bool
	// Progress принимает счётчики копирования/проверки; ошибка отменяет подготовку.
	Progress func(session.BaseProgress) error
}

// Editor обслуживается одним action actor; только WAL flusher читает Log/Snapshot
// независимо. Root/History — единственные авторитеты, native buffer здесь отсутствует.
type Editor struct {
	// Document хранит авторитетные метаданные, revision и право записи.
	Document *document.Document
	// Root — текущая immutable версия текста в Pages.
	Root *document.Root
	// History — единственная глобальная дисковая undo/redo история.
	History *document.History
	// Pages владеет ограниченным кэшем metadata; физические файлы принадлежат storage.
	Pages *document.PageStore
	// Catalogue разрешает immutable raw stores всех достижимых roots.
	Catalogue *document.StoreCatalogue
	// Log содержит Commit истории; один внешний coordinator выполняет периодический Sync.
	Log *session.WAL
	// Generations удерживает снимки и запрещает смену поколения во время мутации.
	Generations *session.Generations
	// View содержит логические cursor/selection/viewport независимо от native окна.
	View *view.View
	// Generation выбирает namespace текущих metadata/WAL/add объектов.
	Generation uint64
	// SourcePath — путь назначения обычного Save; пусто до первого Save As.
	SourcePath string
	// Expected содержит проверенную версию последнего успешного Save или автономной базы.
	Expected source.SourceVersion
	// storage создаёт и открывает private объекты текущего поколения.
	storage EditStorage
	// nextStore выдаёт монотонные ID add stores, не повторяя ID прерванной вставки.
	nextStore uint64
	// checkpoint — ID последнего опубликованного SessionObject в Generation.
	checkpoint uint64
	// pending запрещает вторую подготовку до Commit/Abort первой.
	pending *PreparedEdit
	// savedRoot/savedFormat удерживают savepoint независимо от текущего dirty root.
	savedRoot   document.PageRef
	savedFormat document.Format
}

// PrepareEditor готовит автономную base и общую root/history/WAL модель.
// ctx управляет I/O и отменой; doc — неизменённый Browse документ без истории;
// input — проверяемый источник или nil для нового буфера; storage создаёт private
// объекты вне GUI; options задаёт namespace, источник, readonly и progress.
// Возвращает готовый Editor после durable manifest либо ошибку без разрешения
// ввода. Владение созданными файлами остаётся у storage до Close/Wait даже при отказе.
func PrepareEditor(ctx context.Context, doc *document.Document, input session.BaseInput, storage EditStorage, options EditorOptions) (*Editor, error) {
	if ctx == nil || doc == nil || storage == nil || options.Generation == 0 {
		return nil, ErrInvalid
	}
	options.ReadOnly = options.ReadOnly || doc.IsReadOnly()
	before := doc.Snapshot()
	if before.Mode != document.Browse || before.HistoryID != 0 || before.Dirty {
		return nil, document.ErrInvalid
	}
	if input != nil && (options.Expected.Validate() != nil || before.SourceID == 0 || options.SourcePath == "") {
		return nil, ErrInvalid
	}
	if input == nil && (before.SourceID != 0 || options.Expected != (source.SourceVersion{})) {
		return nil, ErrInvalid
	}
	revision, err := before.Revision.Next()
	if err != nil {
		return nil, err
	}
	create := func(kind platform.ObjectKind, id uint64) (document.PageBackend, error) {
		return storage.Create(ctx, platform.ObjectName{Kind: kind, ID: id, Generation: options.Generation})
	}
	metadata, err := create(platform.RootObject, uint64(before.ID))
	if err != nil {
		return nil, err
	}
	pages, err := document.OpenPageStore(ctx, metadata, 256<<10)
	if err != nil {
		return nil, err
	}
	raw, err := create(platform.BaseObject, 1)
	if err != nil {
		return nil, err
	}
	builder, err := document.NewStoreBuilder(ctx, pages, raw, 1, options.Generation, document.BasePiece, before.Format.Encoding)
	if err != nil {
		return nil, err
	}
	var base *session.PreparedBase
	if input == nil {
		base, err = session.PrepareEmptyBase(ctx, builder, revision, before.Format)
	} else {
		base, err = session.PrepareBase(ctx, input, options.Expected, builder, revision, before.Format, options.Progress)
	}
	if err != nil {
		return nil, err
	}
	catalogue, err := document.CreateStoreCatalogue(ctx, pages, before.ID)
	if err != nil {
		return nil, err
	}
	catalogue, err = catalogue.Put(ctx, base.Store.Descriptor().Seal)
	if err != nil {
		return nil, err
	}
	history, err := document.CreateHistory(ctx, pages, document.HistoryID(before.ID), base.Root.Reference(), revision)
	if err != nil {
		return nil, err
	}
	walFile, err := create(platform.WALObject, uint64(before.ID))
	if err != nil {
		return nil, err
	}
	log, err := session.CreateWAL(ctx, walFile, session.WALBase{DocumentID: before.ID, Generation: options.Generation, Sequence: 1, Revision: revision, Root: base.Root.Reference(), History: history.Reference()}, nil)
	if err != nil {
		return nil, err
	}
	first, err := base.Root.PositionAtStoredOffset(ctx, 0)
	if err != nil {
		return nil, err
	}
	state := before
	state.RootID, state.HistoryID, state.Revision, state.SaveRevision, state.Mode, state.Recovery = base.Root.ID(), history.Snapshot().ID, revision, revision, document.EditWindowed, document.Protected
	viewState := view.ViewState{ID: view.ViewID(before.ID), DocumentID: before.ID, RootID: base.Root.ID(), Revision: revision, Mode: view.Edit, Projection: view.Windowed, Cursor: first, Viewport: first}
	viewModel, err := view.New(viewState)
	if err != nil {
		return nil, err
	}
	editor := &Editor{Document: doc, Root: base.Root, History: history, Pages: pages, Catalogue: catalogue, Log: log, View: viewModel, Generation: options.Generation, SourcePath: options.SourcePath, Expected: base.Version, storage: storage, nextStore: 1, checkpoint: 1, savedRoot: base.Root.Reference(), savedFormat: before.Format}
	heads := session.GenerationHeads{Root: base.Root.Reference(), History: history.Reference(), Catalogue: catalogue.Reference(), SavedRoot: base.Root.Reference(), Revision: revision, Sequence: 1}
	editor.Generations, err = session.NewGenerations(before.ID, options.Generation, heads, pages, storage)
	if err != nil {
		return nil, err
	}
	manifest, err := create(platform.SessionObject, 1)
	if err != nil {
		return nil, err
	}
	snapshot := session.SessionDocument{Document: state, Root: heads.Root, History: heads.History, SavedRoot: heads.SavedRoot, Catalogue: heads.Catalogue, SavedFormat: before.Format, RecoveryGeneration: options.Generation, WALID: uint64(before.ID), DurableSequence: 1, Source: base.Version, View: viewState}
	if err = writeEditorManifest(ctx, manifest, snapshot, options.SourcePath, options.ReadOnly); err != nil {
		return nil, err
	}
	if err = storage.SyncNames(ctx); err != nil {
		return nil, err
	}
	if err = doc.AdoptPreparedBase(before.Revision, base.Root.ID(), history.Snapshot().ID, document.EditWindowed); err != nil {
		return nil, err
	}
	if err = doc.SetReadOnly(options.ReadOnly); err != nil {
		return nil, err
	}
	return editor, nil
}

// Resolver возвращает consumer port для чтения immutable pieces текущего
// Catalogue. Получатель не владеет постоянным fd: каждый WithPiece закрывает lease.
// Вызов не выполняет I/O; e должен быть успешно подготовлен.
func (e *Editor) Resolver() session.CatalogueResolver {
	return session.CatalogueResolver{Pages: e.Pages, Catalogue: e.Catalogue, Open: e.storage.OpenStore}
}

// WholeRange возвращает полуоткрытый диапазон всего текущего root.
// ctx ограничивает чтение крайних страниц; результат привязан к RootID, а ошибка
// чтения/координат не меняет документ. Пустой root имеет равные концы.
func (e *Editor) WholeRange(ctx context.Context) (document.DocRange, error) {
	p, err := document.NewProvenance(e.Root)
	if err != nil {
		return document.DocRange{}, err
	}
	return p.WholeRange(ctx)
}

// Writable проверяет возможность нового изменения на expected revision.
// Возвращает nil либо ReadOnly/Stale/Busy/ProtectionIncomplete; файловых операций
// и изменения модели нет. Проверка не заменяет проверку revision непосредственно при Commit.
func (e *Editor) Writable(expected document.Revision) error {
	if e == nil || e.Document == nil {
		return ErrInvalid
	}
	state := e.Document.Snapshot()
	if e.Document.IsReadOnly() || state.Mode == document.Browse {
		return document.ErrReadOnly
	}
	if state.Revision != expected {
		return document.ErrStale
	}
	if e.pending != nil {
		return document.ErrBusy
	}
	if session.ObserveProtection(e.Log.Snapshot(), time.Now()).BlockInput {
		return session.ErrProtectionIncomplete
	}
	return nil
}

// boundary сверяет raw offset на строгой границе codec в immutable piece.
func (e *Editor) boundary(ctx context.Context, piece document.Piece, offset uint64) error {
	// Provenance передаёт проверенный immutable piece. У его краёв нечего
	// декодировать: CheckPieceBoundary тоже возвращает здесь nil. Открытие,
	// Size и Close raw store превращали каждый край в несколько лишних RPC.
	if ctx != nil && ctx.Err() == nil && (offset == 0 || offset == piece.Length) {
		return nil
	}
	return e.Resolver().WithPiece(ctx, piece, func(store *document.ImmutableStore) error {
		return source.CheckPieceBoundary(ctx, store, piece, offset)
	})
}

// PreparedEdit принимает произвольное количество bounded UTF-8 chunks. До общего
// Commit root/history/WAL не меняются. Незавершённый add store не удаляется под I/O.
type PreparedEdit struct {
	// beforeCommit готовит derived артефакты уже sealed draft до единственной WAL публикации.
	beforeCommit func(context.Context, *document.Root, *document.StoreCatalogue) error
	// owner остаётся единственным владельцем Document/Root/History.

	owner *Editor
	// expected/span привязывают исходный диапазон к проверенной revision.
	expected document.Revision
	span     document.DocRange
	// group объединяет всю потоковую вставку в одну запись общей истории.
	group uint64
	// mutation удерживает поколение от смены до публикации или отказа.
	mutation *session.GenerationMutation
	// builder/payload записывают строгий encoded add store порциями.
	builder *document.StoreBuilder
	payload *source.EditPayload
	bytes   uint64
	// received считает исходные bytes native; bytes — после нормализации вставки.
	received uint64
	// normalizer переносит CR через границы chunks только нового ввода.
	normalizer source.InsertionEOL
	// failed запоминает первый отказ; finished запрещает повторное завершение.
	failed   error
	finished bool
	// relocated отмечает вставку, перенесённую перед нечётным последним байтом
	// UTF-16: native показывает её в другом месте, проекция перестраивается.
	relocated bool
	// format — формат нового root: прежний либо UTF-8 после согласия пользователя
	// на смену кодировки, когда вставка не представима в прежней.
	format document.Format
}

// BeginEdit резервирует одну транзакцию на expected revision и span этого
// root. ctx ограничивает проверку Unicode границ; group — ненулевой ID общей undo
// группы. Возвращает PreparedEdit, который caller обязан Commit либо Abort, или
// ошибку прав/версии/ресурса/I/O без изменения текста и истории.
func (e *Editor) BeginEdit(ctx context.Context, expected document.Revision, span document.DocRange, group uint64) (*PreparedEdit, error) {
	if ctx == nil || group == 0 {
		return nil, ErrInvalid
	}
	if err := e.Writable(expected); err != nil {
		return nil, err
	}
	p, err := document.NewProvenance(e.Root)
	if err != nil {
		return nil, err
	}
	if err = p.CheckRange(ctx, span, e.boundary); err != nil {
		return nil, err
	}
	relocated := false
	if span.Start == span.End {
		var before document.DocPosition
		if before, relocated, err = e.beforeUTF16Tail(ctx, span.Start); err != nil {
			return nil, err
		}
		if relocated {
			span = document.DocRange{Start: before, End: before}
		}
	}
	capture, err := e.Generations.Capture()
	if err != nil {
		return nil, err
	}
	mutation, err := e.Generations.BeginMutation(capture)
	if err != nil {
		return nil, err
	}
	edit := &PreparedEdit{owner: e, expected: expected, span: span, group: group, mutation: mutation, normalizer: source.InsertionEOL{Ending: e.Root.Format().InsertionEOL}, relocated: relocated, format: e.Root.Format()}
	e.pending = edit
	return edit, nil
}

// ConvertToUTF8 одной записью истории group переводит документ ревизии expected
// в UTF-8 без BOM с прежним InsertionEOL. Текст не меняется: прежние pieces
// сохраняют свою кодировку, новые вставки и сохранение используют UTF-8.
// Возвращает ошибку проверки/I/O/Commit.
func (e *Editor) ConvertToUTF8(ctx context.Context, expected document.Revision, group uint64) error {
	whole, err := e.WholeRange(ctx)
	if err != nil {
		return err
	}
	p, err := e.BeginEdit(ctx, expected, document.DocRange{Start: whole.Start, End: whole.Start}, group)
	if err != nil {
		return err
	}
	p.format = document.Format{Encoding: document.UTF8, InsertionEOL: e.Root.Format().InsertionEOL}
	return p.Commit(ctx)
}

// beforeUTF16Tail возвращает позицию перед нечётным последним байтом UTF-16, если
// position стоит после него: вставка туда выполняется перед этим байтом, чтобы
// неполная единица оставалась в конце документа, а не отклоняла ввод.
func (e *Editor) beforeUTF16Tail(ctx context.Context, position document.DocPosition) (document.DocPosition, bool, error) {
	if encoding := e.Root.Format().Encoding; encoding != document.UTF16LE && encoding != document.UTF16BE {
		return position, false, nil
	}
	stored := e.Root.Stats().StoredBytes
	if stored%2 == 0 {
		return position, false, nil
	}
	offset, err := e.Root.StoredOffsetOf(ctx, position)
	if err != nil || offset != stored {
		return position, false, err
	}
	before, err := e.Root.PositionAtStoredOffset(ctx, stored-1)
	return before, err == nil, err
}

// Append принимает очередную заимствованную UTF-8 порцию data длиной 1..256 КиБ.
// ctx управляет дисковой записью, граница порции может разрывать символ/CRLF.
// Новые окончания нормализуются в InsertionEOL; результат — ошибка кодировки/
// ресурса/I/O/отмены или nil. Ошибка запоминается и запрещает последующий Commit.
func (p *PreparedEdit) Append(ctx context.Context, data []byte) error {
	if p == nil || ctx == nil || p.finished {
		return ErrInvalid
	}
	if p.failed != nil {
		return p.failed
	}
	if len(data) == 0 || len(data) > 256<<10 || uint64(len(data)) > math.MaxInt64-p.received {
		p.failed = ErrInvalid
		return p.failed
	}
	p.failed = p.normalizer.Feed(data, false, func(part []byte) error { return p.appendEncoded(ctx, part) })
	if p.failed == nil {
		p.received += uint64(len(data))
	}
	return p.failed
}

// appendEncoded записывает уже нормализованную порцию в единственный add store.
func (p *PreparedEdit) appendEncoded(ctx context.Context, data []byte) error {
	if uint64(len(data)) > math.MaxInt64-p.bytes {
		return document.ErrOverflow
	}
	if p.payload == nil {
		e := p.owner
		if e.nextStore == math.MaxUint64 {
			p.failed = document.ErrOverflow
			return p.failed
		}
		e.nextStore++
		raw, err := e.storage.Create(ctx, platform.ObjectName{Kind: platform.AddObject, ID: e.nextStore, Generation: e.Generation})
		if err != nil {
			p.failed = err
			return err
		}
		p.builder, err = document.NewStoreBuilder(ctx, e.Pages, raw, e.nextStore, e.Generation, document.AddPiece, p.format.Encoding)
		if err != nil {
			p.failed = err
			return err
		}
		p.payload, err = source.NewEditPayload(p.builder)
		if err != nil {
			p.failed = err
			return err
		}
	}
	p.failed = p.payload.Append(ctx, p.bytes, data)
	if p.failed == nil {
		p.bytes += uint64(len(data))
	}
	return p.failed
}

// Received возвращает количество принятых bytes исходного UTF-8 до EOL
// нормализации; результат используется для проверки native End/подтверждения Data.
// Метод не выполняет I/O и вызывается тем же action actor, что Append/Commit.
func (p *PreparedEdit) Received() uint64 { return p.received }

// Abort завершает подготовку без публикации root/history и освобождает
// резервацию поколения. Возвращает ошибку повторного завершения/неверного owner;
// рабочие файлы не удаляются, пока их физический владелец не подтверждён.
func (p *PreparedEdit) Abort() error {
	if p == nil || p.finished {
		return ErrInvalid
	}
	p.finished = true
	if p.payload != nil {
		p.payload.Abort()
	}
	p.owner.pending = nil
	return p.mutation.Abort(false)
}

// Commit завершает UTF-8/EOL поток и публикует ровно один root/history Commit.
// ctx ограничивает подготовку и публикацию; повторный вызов недопустим. Возвращает
// ошибку до Commit без изменения модели, Uncertain при неизвестном исходе или
// ошибку переноса viewport после известного Commit. Caller сверяет revision и
// восстанавливает проекцию из авторитетного root, не объявляет такой исход откатом.
func (p *PreparedEdit) Commit(ctx context.Context) (failure error) {
	if p == nil || ctx == nil || p.finished {
		return ErrInvalid
	}
	e := p.owner
	uncertain, committed := false, false
	defer func() {
		p.finished = true
		e.pending = nil
		if !committed {
			failure = errors.Join(failure, p.mutation.Abort(uncertain))
		}
	}()
	if p.failed != nil {
		return p.failed
	}
	if err := p.normalizer.Feed(nil, true, func(part []byte) error { return p.appendEncoded(ctx, part) }); err != nil {
		return err
	}
	if e.Document.IsReadOnly() || e.Document.Snapshot().Mode == document.Browse {
		return document.ErrReadOnly
	}
	if e.Document.Snapshot().Revision != p.expected {
		return document.ErrStale
	}
	if session.ObserveProtection(e.Log.Snapshot(), time.Now()).BlockInput {
		return session.ErrProtectionIncomplete
	}
	var input document.PieceStream
	catalogue := e.Catalogue
	var store *document.ImmutableStore
	if p.payload != nil {
		var err error
		store, err = p.payload.Seal(ctx, p.bytes)
		if err != nil {
			return err
		}
		if store != nil {
			d := store.Descriptor()
			catalogue, err = catalogue.Put(ctx, d.Seal)
			if err != nil {
				return err
			}
			piece, err := store.Piece(0, d.Bytes, document.Count{Known: true, Value: p.bytes}, document.Count{})
			if err != nil {
				return err
			}
			input = document.PieceStream{Count: 1, Next: func(ctx context.Context) (document.Piece, error) { return piece, ctx.Err() }}
		}
	}
	insertBytes := uint64(0)
	if store != nil {
		insertBytes = store.Descriptor().Bytes
	}
	if err := p.checkUTF16Tail(ctx, insertBytes); err != nil {
		return err
	}
	journal := &session.Journal{Log: e.Log}
	if store != nil {
		d := store.Descriptor()
		sent := false
		journal.NewStores = func(ctx context.Context) (session.WALStore, bool, error) {
			if sent {
				return session.WALStore{}, false, ctx.Err()
			}
			sent = true
			return session.WALStore{ID: d.ID, Generation: d.Generation, Kind: d.Kind, Seal: d.Seal}, true, ctx.Err()
		}
	}
	tx, err := document.PrepareTransaction(ctx, e.Document, e.Root, p.span, input, p.format, e.boundary)
	if err != nil {
		return err
	}
	if p.beforeCommit != nil {
		if err = e.Pages.Sync(ctx); err != nil {
			return err
		}
		if err = p.beforeCommit(ctx, tx.Root(), catalogue); err != nil {
			tx.Abort()
			return err
		}
	}
	if err = tx.CommitWithJournal(ctx, e.Document, e.History, p.group, journal); err != nil {
		uncertain = errors.Is(err, document.ErrCommitUncertain)
		return err
	}
	beforeRoot := e.Root
	e.Root, e.Catalogue = tx.Root(), catalogue
	state := e.Document.Snapshot()
	if err = p.mutation.Complete(session.GenerationHeads{Root: e.Root.Reference(), History: e.History.Reference(), Catalogue: e.Catalogue.Reference(), SavedRoot: e.savedRoot, Revision: state.Revision, Sequence: e.Log.Snapshot().CommittedSequence}); err != nil {
		uncertain = true
		_ = e.Document.SetRecovery(document.ProtectionFailed)
		return err
	}
	committed = true
	return e.viewAfterEdit(context.WithoutCancel(ctx), beforeRoot, p.span, insertBytes)
}

// checkUTF16Tail допускает нечётный байт UTF-16 только в конце документа: add
// store нечётной длины insertBytes (Encoder восстановил последний байт из тройки
// проекции) должен заканчивать документ. Вставку после нечётного конца root
// BeginEdit уже перенёс перед ним.
func (p *PreparedEdit) checkUTF16Tail(ctx context.Context, insertBytes uint64) error {
	root := p.owner.Root
	if encoding := p.format.Encoding; encoding != document.UTF16LE && encoding != document.UTF16BE {
		return nil
	}
	stored := root.Stats().StoredBytes
	start, err := root.StoredOffsetOf(ctx, p.span.Start)
	if err != nil {
		return err
	}
	end, err := root.StoredOffsetOf(ctx, p.span.End)
	if err != nil {
		return err
	}
	if insertBytes%2 != 0 && end != stored || stored%2 != 0 && start == stored && insertBytes != 0 {
		return errUTF16Tail
	}
	return nil
}

// Replace заменяет span на expected revision одной группой group.
// ctx управляет отменой; stream синхронно передаёт произвольное число bounded
// UTF-8 порций и прекращает работу при ошибке emit; nil stream означает удаление.
// Возвращает ошибку проверки/кодировки/I/O/Commit; пользовательский файл не сохраняет.
func (e *Editor) Replace(ctx context.Context, expected document.Revision, span document.DocRange, group uint64, stream func(func([]byte) error) error) error {
	p, err := e.BeginEdit(ctx, expected, span, group)
	if err != nil {
		return err
	}
	if stream != nil {
		var sticky error
		err = stream(func(data []byte) error {
			if sticky == nil {
				sticky = p.Append(ctx, data)
			}
			return sticky
		})
		if err = errors.Join(err, sticky); err != nil {
			return errors.Join(err, p.Abort())
		}
	}
	return p.Commit(ctx)
}

// StepHistory выполняет undo при redo=false либо redo при redo=true
// на expected revision. ctx управляет чтением и записью общего WAL. Возвращает
// ошибку границы истории/версии/readonly/защиты/I/O; успешный шаг создаёт новую
// revision без native undo и сохраняет достижимые stores прежних roots.
func (e *Editor) StepHistory(ctx context.Context, expected document.Revision, redo bool) (failure error) {
	if ctx == nil {
		return ErrInvalid
	}
	if err := e.Writable(expected); err != nil {
		return err
	}
	capture, err := e.Generations.Capture()
	if err != nil {
		return err
	}
	mutation, err := e.Generations.BeginMutation(capture)
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		if !complete {
			failure = errors.Join(failure, mutation.Abort(errors.Is(failure, document.ErrCommitUncertain)))
		}
	}()
	journal := &session.Journal{Log: e.Log}
	beforeRoot := e.Root
	if redo {
		err = document.RedoDocumentWithJournal(ctx, e.Document, e.History, expected, journal)
	} else {
		err = document.UndoDocumentWithJournal(ctx, e.Document, e.History, expected, journal)
	}
	if err != nil {
		return err
	}
	e.Root, err = document.LoadRoot(ctx, e.Pages, e.History.Snapshot().Root)
	if err != nil {
		return document.UncertainCommit(err)
	}
	state := e.Document.Snapshot()
	if err = mutation.Complete(session.GenerationHeads{Root: e.Root.Reference(), History: e.History.Reference(), Catalogue: e.Catalogue.Reference(), SavedRoot: e.savedRoot, Revision: state.Revision, Sequence: e.Log.Snapshot().CommittedSequence}); err != nil {
		return document.UncertainCommit(err)
	}
	complete = true
	return e.viewAfterHistory(context.WithoutCancel(ctx), beforeRoot)
}

// StreamUTF8 читает span текущего root в UTF-8 без BOM, сохраняя исходные EOL.
// ctx управляет отменой/I/O; emit заимствует порцию ≤64 КиБ только до возврата.
// Возвращает ошибку Unicode/границ/I/O/callback; полного RAM буфера не создаёт.
func (e *Editor) StreamUTF8(ctx context.Context, span document.DocRange, emit func([]byte) error) error {
	if e == nil || emit == nil {
		return ErrInvalid
	}
	p, err := document.NewProvenance(e.Root)
	if err != nil {
		return err
	}
	return source.ReadRootUTF8(ctx, p, span, e.Resolver(), emit)
}

// appendExact сохраняет окончания исходного диапазона при потоковой массовой
// замене. Отложенный CR нового replacement сначала завершается отдельно, чтобы
// исходный LF после вставки не склеился с ним в неявный CRLF.
func (p *PreparedEdit) appendExact(ctx context.Context, data []byte) error {
	if p == nil || ctx == nil || p.finished || len(data) > 256<<10 {
		return ErrInvalid
	}
	if p.failed != nil {
		return p.failed
	}
	if err := p.normalizer.Feed(nil, true, func(part []byte) error { return p.appendEncoded(ctx, part) }); err != nil {
		p.failed = err
		return err
	}
	p.failed = p.appendEncoded(ctx, data)
	return p.failed
}
