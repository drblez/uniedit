package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"sync/atomic"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
	"git.drblez.ru/drblez/uniedit/internal/launch"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/scripting"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/structured"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/update"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// DesktopOptions задаёт входные файлы, worker executable, private state и наблюдение.
type DesktopOptions struct {
	// Startup задаёт CLI пути и право readonly.
	Startup StartupOptions
	// LaunchRequests принимает запросы Windows bootstrap с backpressure;
	// nil сохраняет обычный запуск. Desktop владеет не более чем одним batch.
	LaunchRequests <-chan launch.Request
	// BasePath — абсолютная база относительных имён; WorkerExecutable — абсолютный helper.
	BasePath, WorkerExecutable string
	// StatePath задаёт изолированное служебное хранилище; пустое значение выбирает каталог ОС.
	StatePath string
	// LogPath — каталог журнала редактора uniedit.log; пустое значение отключает журнал.
	LogPath string
	// IndexingPolicy допускает автоматический фон лишь после пяти реальных A/B пар;
	// nil отключает автоматическое построение, явный --index остаётся отдельным запросом.
	IndexingPolicy *source.IndexPolicy
	// MemoryLimitBytes — предел памяти редактора (RSS процессов и резервы); сверх
	// него документ показывается по частям. Ноль — worker.DefaultMemoryLimit.
	MemoryLimitBytes uint64
	// MaxWorkingBytes ограничивает один дополнительный peak, при котором ещё
	// выбирается Full; ноль — без отдельного предела. Операции он не отклоняет.
	MaxWorkingBytes uint64
	// StyleRunner подменяет только backend необязательного lex вызова.
	// ctx — срок/отмена, pool — controlled workers, documentID/request/hash —
	// immutable snapshot, files — пять заимствованных cache capabilities.
	// Возвращает reply/ошибку без публикации native текста; nil — production backend.
	StyleRunner func(context.Context, *worker.Pool, uint64, highlight.BaselineRequest, [32]byte, [5]*worker.RemoteFile) (highlight.BaselineReply, error)
	// BudgetUpdates принимает новые RAM бюджеты от владельца конфигурации; nil отключает обновления.
	// Последнее значение применяется к проекции активного документа без правки текста.
	BudgetUpdates <-chan uint64
	// Observe синхронно принимает счётчики без текста/путей; callback должен быстро возвращаться.
	Observe func(DesktopEvent)
	// UpdateVersion задаёт версию установленной Windows-сборки для запроса обновлений.
	UpdateVersion string
	// InstallUpdate принимает установщик только после штатного закрытия редактора.
	InstallUpdate func(*update.Installer)
}

// События не содержат текста или путей и пригодны для локальных метрик/приёмки.
type DesktopEvent struct {
	// StructuredLine/Column/Offset содержат только численные исходные координаты ошибки.
	StructuredLine, StructuredColumn, StructuredOffset uint64
	Kind                                               string
	DocumentID                                         document.DocumentID
	ReadOnly                                           bool
	Mode                                               document.Mode
	Duration                                           time.Duration
	Bytes                                              uint64
	// Action — номер выполненного native действия; Revision — текущая ревизия модели.
	Action   uint64
	Revision document.Revision
	// Format используется только ответом явного выбора кодировки открытия.
	Format document.Format
	// View и XOffset описывают логические позиции текущей проекции без текста/путей.
	View    view.ViewState
	XOffset uint64
	// ResultSetID/SearchRows/SearchMatches относятся к поиску, без query/paths.
	ResultSetID, SearchRows, SearchMatches uint64
	// NativeTimeoutCommand — enum неотвеченного ACK; ноль означает другой исход.
	NativeTimeoutCommand uint32
	// NativeFailureStatus — фиксированный ABI status, ноль для прочих ошибок.
	NativeFailureStatus uint32
	// FailureNotice содержит только предопределённое безопасное сообщение,
	// то же, что status bar; исходный error/path/query сюда не копируются.
	FailureNotice string
	// SearchCompleteness — фиксированный enum полноты; пользовательский текст не передаётся.
	SearchCompleteness string
	// SearchWorkers — численный снимок supervisor после terminal поиска; paths,
	// образцы и текст отсутствуют. Используется для диагностики Cancel/Wait/fencing.
	SearchWorkers [4]worker.SupervisorSnapshot
}

// desktopJob — owned ограниченное задание единственного action actor.
type desktopJob struct {
	// commandToken/Upper/Blocks — opaque native transfer, текст в queue не хранится.
	commandToken, commandUpper, commandBlocks uint64
	// line передаёт проверенный LOCATE, ноль оставляет GUI запрос номера.
	line uint64
	// browseOnly запрашивает SourceRoot без подготовки Edit.
	browseOnly bool
	// startupFile отличает исходный аргумент CLI от последующего открытия.
	startupFile bool
	// installUpdate отличает обычный выход от закрытия ради установки.
	installUpdate bool
	// follow включает живое наблюдение при явном открытии журнала редактора.
	follow bool
	// wrapOnOpen сохраняет настройку существующей вкладки при перечитывании.
	wrapOnOpen bool
	// readOnlyOnOpen восстанавливает явный запрет правки независимо от прав файла.
	readOnlyOnOpen bool
	// position передаёт точную позицию внутреннего refresh без округления шкалой.
	position             *document.DocPosition
	style                *desktopStyleResult
	format               *document.Format
	context              context.Context
	path                 string
	action               uint64
	document             uint64
	token                uint64
	view                 qt.Handle
	revision, generation uint64
	// frame и snapshot уже скопированы из owned native payload.
	frame    *qt.EditFrame
	snapshot *qt.ViewSnapshot
	arg      uint64
	// resultRequest содержит только проверенные opaque ID/ordinal результата.
	resultRequest    *qt.ResultsRequest
	structureRequest *qt.StructureRequest
	// exportFallback передаёт frozen prefix после отказа clipboard по ресурсам.
	exportFallback *desktopExportJob
	// panelState — JSON запомненных значений панелей для записи в профиль.
	panelState []byte
}

// desktopResult возвращает terminal исход одного задания transport loop.
type desktopResult struct {
	job     desktopJob
	event   DesktopEvent
	failure error
	tabs    int
}

// desktopRecord связывает одну Go-модель с текущей native проекцией и pending I/O.
type desktopRecord struct {
	// externalSeen подавляет повтор окна для уже подтверждённой внешней версии.
	externalSeen *externalObservation
	// structure — optional lazy cache текущего immutable snapshot.
	structure *desktopStructure

	// gutter mapping не хранит текст/полный индекс: одна доказанная source line опора.
	gutterView       qt.Handle
	gutterGeneration uint64
	gutterAnchor     gutterLineAnchor
	// columns управляет только визуальной шкалой текущей вкладки.
	columns bool
	// filter удерживает только derived visibility и исходный native view для RESET.
	filter *desktopFilter
	// filterPending сохраняет условия после отказа rebuild уже изменённого root.
	filterPending *filterRebuild
	// indexInput/indexNext принадлежат idle actor, не отдельному потоку/таймеру.
	indexInput     *worker.RemoteFile
	indexNext      *source.SparseAnchor
	indexRequested bool
	// indexManual отличает явный запрос от автоматически разрешённого фона.
	indexManual bool
	indexStatus string
	// follow/followFile принадлежат serial desktop owner; файл закрывается при Stop.
	follow     *source.Follow
	followFile *worker.RemoteFile
	// followResetRevision отделяет безопасный replay клавиш после append от rotation/truncate.
	followResetRevision uint64
	// autoScroll независим от разрешения Follow.
	autoScroll   bool
	followStatus string
	// pendingProjection сохраняет Browse до ресурсного допуска и полного native swap.
	pendingProjection bool
	// hidden удерживает дополнительный native handle при неизвестном Dispose/swap.
	hidden *desktopRecord
	// language сохраняет выбор подсветки независимо от текста и истории.
	language uint8
	// styleLanguage связывает результат лексера с текущим языком подсветки.
	styleLanguage uint8
	// styleUsed позволяет сбросить прежнюю тему при Save As в обычный текст.
	styleUsed   bool
	styleStatus qt.StylingStatus
	// saveTarget/saveAs удерживают конкретное назначение отказавшего Save As до решения пользователя.
	saveTarget string
	saveAs     bool
	discard    bool
	// blankRevision отличает автоматически открытую пустую вкладку от пользовательского черновика.
	blankRevision document.Revision
	source        *OpenedSource
	handle        qt.Handle
	generation    uint64
	// revision/root описывают показанную native проекцию, даже если модель уже продвинулась.
	revision uint64
	root     document.RootID
	editor   *Editor
	page     *view.ViewportPage
	serial   uint64
	xOffset  uint64
	// zoom хранит пользовательский SCI_GETZOOM; снимается вместе с оболочкой.
	zoom int32
	// browseSession/browseCheckpoint выбирают metadata SourceRoot без копирования лога.
	browseSession, browseCheckpoint uint64
	// navigationIndex хранит только ограниченные опорные точки SourceRoot.
	navigationIndex *source.SparseIndex
	// verticalGoal сохраняет столбец при движении через короткие строки.
	verticalGoal document.Count
	// keepViewport допускает независимую глобальную прокрутку без переноса cursor.
	keepViewport bool
	full         bool
	seq          uint64
	edit         *desktopEdit
	// findQuery хранит семантику общего matcher для Find Next без повторного диалога.
	findQuery *nativeSearchQuery
	// findEmpty отличает уже показанный нулевой hit от нового поиска на cursor.
	findEmpty         document.DocPosition
	findEmptyRevision document.Revision
	// pendingSave сохраняется до BeginSave; после аварии блокирует слепой повтор.
	pendingSave  platform.ObjectName
	heldSave     *worker.RemoteSave
	heldSnapshot *document.RootSnapshot
}

// desktopOwner сериализует мутации всех документов; Poll и WAL работают независимо.
type desktopOwner struct {
	// lineGutter включает явную проверку номеров только для показанного поля P2.
	lineGutter bool
	// structureNativeMemory удерживает bounded Qt model cache до Clear ACK.
	structureNativeMemory *worker.MemoryLease
	heldStructureBudgets  []*structuredBudget
	// commandHistory живёт только до закрытия текущего сеанса, без persist.
	commandHistory *command.History
	// profile владеет только UI preferences, отдельный State journal не содержит текста.
	profile        session.Profile
	profileFile    *worker.RemoteFile
	profileJournal *session.ProfileJournal
	profileFailure error
	// heldInputs сохраняет admission native копии до подтверждённого Clear.
	heldCommandInputs, heldLineInputs []*worker.MemoryLease
	// indexActive/searchActive управляют низким приоритетом необязательных порций.
	indexActive     atomic.Bool
	searchActive    atomic.Int64
	preparing       atomic.Uint64     // preparing адресует Browse, обслуживаемый progress callback.
	cancelPreparing atomic.Bool       // cancelPreparing отменяет копию между I/O порциями.
	browse          chan desktopJob   // browse удерживает максимум один запрос соседнего экрана.
	progress        chan DesktopEvent // progress содержит только счётчики, без текста/путей.
	// running ограничивает независимый coordinator подсветки сроком всего desktop.
	running context.Context
	// stop отменяется только ответом пользователя «Да» на запрос прервать долгую
	// операцию при закрытии; он прерывает завершающие шаги и drain закрытия.
	stop context.Context
	// log — журнал редактора для событий вне исхода задания (неудачное восстановление).
	log          *slog.Logger
	styles       *desktopStyles
	styleResults chan desktopStyleResult
	// searches принадлежит actor; pointer публикует fully initialized controller.
	searches      *desktopSearches
	searchesPtr   atomic.Pointer[desktopSearches]
	searchResults chan desktopSearchResult
	// exports работает независимо от action actor; pointer нужен только Cancel.
	exports       *desktopExports
	exportsPtr    atomic.Pointer[desktopExports]
	exportResults chan desktopExportResult
	options       DesktopOptions
	client        *qt.Client
	pool          *worker.Pool
	governor      *worker.MemoryGovernor
	index         *OpenDocuments
	records       map[document.DocumentID]*desktopRecord
	// wrapped хранит визуальный режим вкладки независимо от смены её проекции.
	wrapped map[document.DocumentID]bool
	// externalCursor даёт фоновым вкладкам один metadata probe за тик по кругу.
	externalCursor document.DocumentID
	state          *worker.RemoteDirectory
	namespace      uint64
	protection     *desktopProtection
	prompts        chan qt.Event
	// uiStop отменяет ожидание диалога при закрытии, не прерывая принятый State I/O.
	uiStop context.Context
	// holdInput переносит разрешение клавиатуры к самому концу действия Editor.
	holdInput bool

	registry       *session.Registry
	registryFile   *worker.RemoteFile
	restoreEntries map[document.DocumentID]session.RegistryEntry
	// restoreOrder хранит порядок последних durable записей для порядка вкладок.
	restoreOrder map[document.DocumentID]uint64
	// restoreDocument связывает старую запись с фактически восстановленной вкладкой.
	restoreDocument document.DocumentID
	active          document.DocumentID
	operation       uint64
}

// nextContext выдаёт ненулевой монотонный operation ID для следующего задания.
func (o *desktopOwner) nextContext(ctx context.Context) (context.Context, error) {
	if o.operation == math.MaxUint64 {
		return nil, ErrInvalid
	}
	o.operation++
	return worker.WithOperationID(ctx, o.operation), nil
}

// waitPoolReady ожидает Ready четырёх workers до отмены ctx. Собственного срока
// нет: при загруженном процессоре запуск процессов длится дольше любого
// фиксированного срока, а долгий запуск отмечается IOSnapshot.Overdue и
// останавливается пользователем.
func waitPoolReady(ctx context.Context, pool *worker.Pool) error {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		ready := true
		for _, state := range pool.Snapshots() {
			if !state.Alive || state.Stalled {
				return worker.ErrIOStalled
			}
			ready = ready && state.Ready
		}
		if ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// awaitDesktopMeasurement дренирует события и ждёт единственный memory result.
func awaitDesktopMeasurement(ctx context.Context, future *worker.Future) (worker.CallResult, error) {
	for {
		select {
		case <-ctx.Done():
			return worker.CallResult{}, ctx.Err()
		case result := <-future.Result():
			return result, result.Err
		case _, ok := <-future.Events():
			if !ok {
				select {
				case <-ctx.Done():
					return worker.CallResult{}, ctx.Err()
				case result := <-future.Result():
					return result, result.Err
				}
			}
		}
	}
}

// reserve обновляет OS memory observation и учитывает оценённый peak операции.
func (o *desktopOwner) reserve(ctx context.Context, screen bool) (*worker.MemoryLease, error) {
	if o.pool == nil {
		pool, err := worker.NewPool(o.options.WorkerExecutable, worker.DefaultIOPolicy())
		if err != nil {
			return nil, err
		}
		o.pool = pool
		if err = waitPoolReady(ctx, pool); err != nil {
			return nil, err
		}
	}
	// Замер только обновляет снимок для выбора Full/Windowed и размера порций.
	// Занятый State, неготовый worker или несогласованный ответ операцию не
	// отклоняют: по решению владельца продукта допуска по памяти нет. Замер
	// выполняет общий State owner, поэтому срок RPC не привязан к отмене операции:
	// отмена не прерывает измерительный RPC, а только прекращает ожидание ответа.
	// Ответ всегда забирает отдельная горутина: незабранный ответ задерживал бы
	// следующие замеры, например при быстром перелистывании с отменой страниц.
	measureCtx, measureCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	if ticket, err := o.pool.RequestMemory(measureCtx, o.operation); err != nil {
		measureCancel()
	} else {
		measured := make(chan struct{})
		go func() {
			defer close(measured)
			defer measureCancel()
			if result, err := awaitDesktopMeasurement(measureCtx, ticket.Future); err == nil {
				_ = o.governor.AcceptMeasurement(result, time.Now())
			}
		}()
		select {
		case <-measured:
		case <-ctx.Done():
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	// Одна экранная порция 256 КиБ; запас включает UTF-16/layout native,
	// decoder/raw/RPC buffers и metadata. Полный файл не материализуется.
	peak := worker.PeakEstimate{Known: true, GoBuffers: 128 << 10, Queues: 256 << 10}
	if screen {
		peak = worker.PeakEstimate{Known: true, NativeText: 1 << 20, Layout: 1 << 20, Decode: 256 << 10, GoBuffers: 1 << 20, Queues: 1 << 20}
	}
	profile := worker.Editing
	if screen {
		profile = worker.Browsing
	}
	return o.governor.Reserve(ctx, worker.ViewportRole, profile, peak, now)
}

// request копирует binding показанного native окна, а не новой ревизии модели.
func (o *desktopOwner) request(record *desktopRecord, kind uint32) qt.Request {
	state := record.source.Document.Snapshot()
	return qt.Request{Kind: kind, View: record.handle, DocumentID: uint64(state.ID), ExpectedRevision: record.revision, WindowGeneration: record.generation}
}

// open показывает bounded Browse до подготовки автономной редактируемой базы.
func (o *desktopOwner) open(ctx context.Context, job desktopJob) (event DesktopEvent, failure error) {
	lease, err := o.reserve(ctx, false)
	if err != nil {
		return event, err
	}
	defer lease.Release()
	decision, err := o.index.Begin(ctx, worker.RemoteInspector{Pool: o.pool, Role: worker.ViewportRole, Resources: []worker.ResourceKey{{Generation: 1}}}, OpenRequest{Path: job.path, BasePath: o.options.BasePath, ReadOnly: o.options.Startup.ReadOnly || job.readOnlyOnOpen})
	if err != nil {
		return event, err
	}
	if decision.Existing != 0 {
		record, ok := o.records[decision.Existing]
		if !ok {
			return event, ErrInvalid
		}
		_, err = o.client.Call(ctx, o.request(record, qt.ShowViewCommand), nil)
		o.active = decision.Existing
		if err == nil {
			if record.editor == nil && !job.browseOnly && record.follow == nil {
				err = o.prepareRecord(ctx, record)
			} else if record.pendingProjection {
				err = o.installEditor(ctx, record)
			}
		}
		if err == nil && job.follow && record.editor == nil && (record.follow == nil || !record.follow.Snapshot().Enabled) {
			_, err = o.browseAction(ctx, record, desktopJob{action: qt.FollowAction})
		}
		return DesktopEvent{Kind: "Activated", DocumentID: decision.Existing, Mode: document.Browse, ReadOnly: record.source.ReadOnlyRequested}, err
	}
	ticket := decision.Ticket
	ticket.browseOnly = job.browseOnly
	committed := false
	defer func() {
		if !committed {
			failure = errors.Join(failure, ticket.Abort())
		}
	}()
	lease.Release()
	screenLease, err := o.reserve(ctx, true)
	if err != nil {
		return event, err
	}
	defer screenLease.Release()
	opened, err := readOpenedFormat(ctx, o.pool, ticket, 256<<10, job.format)
	if err != nil {
		return event, err
	}
	state := opened.Document.Snapshot()
	reply, err := o.client.Call(ctx, qt.Request{Kind: qt.CreateBrowseCommand, DocumentID: uint64(state.ID), ExpectedRevision: 1, WindowGeneration: 1, Arg0: uint64(state.RootID)}, nil)
	if reply.View == 0 {
		return event, errors.Join(err, ErrInvalid)
	}
	record := &desktopRecord{source: opened, handle: reply.View, generation: 1, revision: 1, root: state.RootID}
	// Сохраняем owner даже при Cancel после Create ACK для последующего Dispose.
	o.records[state.ID] = record
	defer func() {
		if !committed {
			cleanup, cancel := worker.Detached(ctx)
			defer cancel()
			_, closeErr := o.client.Call(cleanup, o.request(record, qt.DisposeViewCommand), nil)
			failure = errors.Join(failure, closeErr)
			if closeErr == nil {
				delete(o.records, state.ID)
				delete(o.wrapped, state.ID)
			}
		}
	}()
	if err != nil {
		return event, err
	}
	request := o.request(record, qt.BeginPageCommand)
	request.WindowGeneration = opened.Page.WindowGeneration
	request.Arg0 = uint64(state.RootID)
	request.Arg1 = opened.Page.WindowMap.Length
	begun, beginError := o.client.Call(ctx, request, nil)
	if begun.RequestID != 0 && begun.Status == qt.OK {
		record.generation = request.WindowGeneration
		o.records[state.ID] = record
	}
	if beginError != nil {
		return event, beginError
	}
	offset, err := o.appendBrowseFragments(ctx, record, &opened.Page)
	if err != nil {
		return event, err
	}
	if _, err = o.client.Call(ctx, o.request(record, qt.FinishPageCommand), nil); err != nil {
		return event, err
	}
	payload, err := (qt.TabState{Title: filepath.Base(opened.Source.Path), Format: state.Format, Mode: document.Browse, ReadOnly: true, Line: document.Count{Value: 1, Known: true}, Column: document.Count{Value: 1, Known: true}}).Payload()
	if err != nil {
		return event, err
	}
	request = o.request(record, qt.SetTabStateCommand)
	request.Arg0 = uint64(1)<<qt.CloseTabAction | uint64(1)<<qt.FindAction | uint64(1)<<qt.FindNextAction | uint64(1)<<qt.GoToLineAction | uint64(1)<<qt.SelectAllAction | uint64(1)<<qt.CopyAction
	if _, err = o.client.Call(ctx, request, payload); err != nil {
		return event, err
	}
	if _, err = o.client.Call(ctx, o.request(record, qt.ShowViewCommand), nil); err != nil {
		return event, err
	}
	if err = ticket.Complete(state.ID); err != nil {
		return event, err
	}
	committed = true
	// Native уже владеет своей ограниченной копией; Go не хранит дубликат экрана.
	record.page = &opened.Page
	if job.wrapOnOpen {
		if o.wrapped == nil {
			o.wrapped = make(map[document.DocumentID]bool)
		}
		o.wrapped[state.ID] = true
		req := o.request(record, qt.WrapCommand)
		req.Arg0 = 1
		if _, err = o.client.Call(ctx, req, nil); err != nil {
			return event, err
		}
	}
	if err = o.navigationMetadata(ctx, record); err != nil {
		return event, err
	}
	if job.browseOnly {
		if job.follow {
			if _, err = o.browseAction(ctx, record, desktopJob{action: qt.FollowAction}); err != nil {
				return event, err
			}
		}
		if o.options.Startup.Index || o.options.IndexingPolicy != nil && o.options.IndexingPolicy.Snapshot().Allowed {
			r := record
			r.indexManual = o.options.Startup.Index
			r.indexRequested = true
			o.indexActive.Store(true)
		}
		o.tryStyling(ctx, record, false)
		if err = o.tabMetadata(ctx, record); err != nil {
			return event, err
		}
		if err = o.checkpointRecord(ctx, record, false); err != nil {
			return event, err
		}
		return DesktopEvent{Kind: "BrowseOpened", DocumentID: state.ID, ReadOnly: true, Mode: document.Browse, Bytes: offset}, nil
	}
	if err = o.prepareRecord(ctx, record); err != nil {
		// Browse остаётся доступным; не выдаём незащищённую модель за готовый Edit.
		return DesktopEvent{DocumentID: state.ID}, err
	}
	return DesktopEvent{Kind: "Opened", DocumentID: state.ID, ReadOnly: opened.ReadOnlyRequested, Mode: opened.Document.Snapshot().Mode, Bytes: offset}, nil
}

// closeTab забывает identity только после подтверждённого native Dispose.
func (o *desktopOwner) closeTab(ctx context.Context, job desktopJob) (DesktopEvent, error) {
	record, ok := o.records[document.DocumentID(job.document)]
	if !ok || record.handle != job.view {
		return DesktopEvent{}, document.ErrStale
	}
	if err := o.stopIndex(ctx, record); err != nil {
		return DesktopEvent{}, err
	}
	if err := o.stopFollow(ctx, record); err != nil {
		return DesktopEvent{}, err
	}
	request := o.request(record, qt.DisposeViewCommand)
	if request.ExpectedRevision != job.revision || request.WindowGeneration != job.generation {
		return DesktopEvent{}, document.ErrStale
	}
	// Вид, оставленный неудавшейся подменой в installEditor, удаляется вместе с
	// основным, как при завершении приложения: иначе он оставался вкладкой
	// забытого документа, и действия меню из неё завершались отказом «устаревшая
	// версия документа или окна». Фильтр к этому моменту уже сброшен closeDocument.
	if record.hidden != nil {
		if _, err := o.client.Call(ctx, o.request(record.hidden, qt.DisposeViewCommand), nil); err != nil && !qt.IsStatus(err, qt.StaleHandle) {
			return DesktopEvent{}, err
		}
		record.hidden = nil
	}
	if _, err := o.client.Call(ctx, request, nil); err != nil {
		return DesktopEvent{}, err
	}
	record.releaseSearchQuery()
	delete(o.records, document.DocumentID(job.document))
	delete(o.wrapped, document.DocumentID(job.document))
	if err := o.index.Forget(document.DocumentID(job.document)); err != nil {
		return DesktopEvent{}, err
	}
	return DesktopEvent{Kind: "Closed", DocumentID: document.DocumentID(job.document)}, nil
}

// shutdown выполняет drain вне GUI и не выдаёт неизвестный Wait за успех. Срока по
// часам нет: долгую операцию при закрытии прерывает только ответ пользователя на
// запрос (o.stop), иначе drain дожидается её завершения.
func (o *desktopOwner) shutdown() error {
	// Только фиксированные этапы: диагностике не нужны пути или содержимое.
	stageError := func(stage string, err error) error {
		if err == nil {
			return nil
		}
		return fmt.Errorf("завершение: %s: %w", stage, err)
	}
	ctx := worker.WithStop(o.stop, o.stop)
	ctx = worker.WithOperationID(ctx, math.MaxUint64-1)
	_, failure := o.client.Call(ctx, qt.Request{Kind: qt.CancelDialogCommand}, nil)
	// Ответ отменённой панели мог прийти уже после прекращения prompt ожидания.
drainPrompts:
	for {
		select {
		case event := <-o.prompts:
			if event.Payload != 0 {
				failure = errors.Join(failure, qt.FreePayload(event.Payload))
			}
		default:
			break drainPrompts
		}
	}
	_, openError := o.client.Call(ctx, qt.Request{Kind: qt.CancelOpenCommand}, nil)
	failure = errors.Join(failure, openError)
	if o.protection != nil {
		o.protection.stop()
		select {
		case err := <-o.protection.done:
			failure = errors.Join(failure, err)
		case <-ctx.Done():
			failure = errors.Join(failure, ctx.Err())
		}
	}
	// Ранее отменённый readonly RPC мог оставить fence общего тома уже до
	// shutdown. Снимаем его только через физический Wait/inspection читателя,
	// прежде чем обращаться к State. Здоровые фоновые owners здесь не отменяем.
	if o.pool != nil {
		restarted, err := o.pool.RecoverReadOnly(ctx, o.options.WorkerExecutable)
		failure = errors.Join(failure, stageError("отменённые читатели", err))
		if err == nil && restarted != 0 {
			failure = errors.Join(failure, stageError("готовность читателей", waitPoolReady(ctx, o.pool)))
		}
	}
	records, shellError := o.captureShell(ctx)
	failure = errors.Join(failure, stageError("состояние оболочки", shellError))
	if shellError != nil {
		records = nil
		for _, record := range o.records {
			records = append(records, record)
		}
	}
	for _, record := range records {
		state := record.source.Document.Snapshot()
		id := state.ID
		if record.filterPending != nil {
			releaseFilterMoves(record.filterPending.old.moves)
		}
		record.releaseSearchQuery()
		if record.edit != nil && record.edit.proposal != nil {
			failure = errors.Join(failure, record.edit.proposal.Abort())
		}
		if !record.pendingProjection {
			failure = errors.Join(failure, stageError("состояние вида", o.capture(ctx, record, nil)))
		}
		if record.editor != nil {
			failure = errors.Join(failure, stageError("WAL", record.editor.Log.Sync(ctx)))
		}
		// Не восстанавливаем нетронутую автосозданную вкладку после штатного выхода.
		closeBlank := record.blankRevision != 0 && state.Revision == record.blankRevision && state.SourceID == 0 &&
			record.heldSave == nil && record.pendingSave.ID == 0 && failure == nil
		failure = errors.Join(failure, stageError("checkpoint документа", o.checkpointRecord(ctx, record, closeBlank)))
		failure = errors.Join(failure, stageError("Follow Close", errors.Join(o.stopIndex(ctx, record), o.stopFollow(ctx, record))))
		if record.filter != nil {
			_, e := o.client.Call(ctx, o.request(record.filter.original, qt.DisposeViewCommand), nil)
			failure = errors.Join(failure, e, record.filter.close(ctx))
			releaseFilterMoves(record.filter.moves)
		}
		if record.hidden != nil {
			_, err := o.client.Call(ctx, o.request(record.hidden, qt.DisposeViewCommand), nil)
			if !qt.IsStatus(err, qt.StaleHandle) {
				failure = errors.Join(failure, err)
			}
		}
		_, err := o.client.Call(ctx, o.request(record, qt.DisposeViewCommand), nil)
		failure = errors.Join(failure, stageError("native view", err))
		if err == nil {
			delete(o.records, id)
			delete(o.wrapped, id)
		}
	}
	// Native копии очищаются до release Go admission, даже при повторном RunDesktop.
	_, structureError := o.client.Call(ctx, qt.Request{Kind: qt.StructureClearCommand}, nil)
	failure = errors.Join(failure, stageError("дерево", structureError))
	if structureError == nil && o.structureNativeMemory != nil {
		o.structureNativeMemory.Release()
		o.structureNativeMemory = nil
	}
	_, lineError := o.client.Call(ctx, qt.Request{Kind: qt.LineClearCommand}, nil)
	failure = errors.Join(failure, stageError("строковые метки", lineError))
	if lineError == nil {
		for _, lease := range o.heldLineInputs {
			lease.Release()
		}
		o.heldLineInputs = nil
	}
	_, commandError := o.client.Call(ctx, qt.Request{Kind: qt.CommandClearCommand}, nil)
	failure = errors.Join(failure, stageError("история команд", commandError))
	if commandError == nil {
		for _, lease := range o.heldCommandInputs {
			lease.Release()
		}
		o.heldCommandInputs = nil
		if o.commandHistory != nil {
			o.commandHistory.Close()
		}
	}
	if o.profileFile != nil {
		failure = errors.Join(failure, stageError("настройки", o.profileFile.Close(ctx)))
	}
	if o.registryFile != nil {
		failure = errors.Join(failure, stageError("registry", o.registryFile.Close(ctx)))
	}
	if o.state != nil {
		failure = errors.Join(failure, stageError("state directory", o.state.Close(ctx)))
	}
	// Только после critical State barrier допускается отмена производных owners.
	// Cancel readonly preview может временно fence общий том до физического Wait;
	// это не должно опережать защиту root/WAL/registry несохранённых документов.
	if o.exports != nil {
		failure = errors.Join(failure, stageError("экспорт", o.exports.Close(ctx)))
	}
	if o.searches != nil {
		failure = errors.Join(failure, stageError("поиск", o.searches.Close(ctx)))
	}
	if o.styles != nil {
		o.styles.cancel()
		select {
		case err := <-o.styles.done:
			failure = errors.Join(failure, err)
		case <-ctx.Done():
			failure = errors.Join(failure, ctx.Err())
		}
	}
	if o.pool != nil {
		o.pool.Stop()
		waitErr := o.pool.Wait(ctx)
		if waitErr == nil {
			for _, budget := range o.heldStructureBudgets {
				failure = errors.Join(failure, budget.close())
			}
			o.heldStructureBudgets = nil
		}
		failure = errors.Join(failure, waitErr)
		if waitErr == nil && o.styles != nil {
			failure = errors.Join(failure, o.styles.releaseHeld())
		}
		if waitErr == nil && o.searches != nil {
			o.searches.releaseExited()
		}
	}
	return failure
}

// desktopNotice переводит внутреннюю ошибку в сообщение без путей и содержимого.
func desktopNotice(err error) string {
	var structuredProblem *structured.SyntaxError
	if errors.As(err, &structuredProblem) {
		return structuredProblem.Error()
	}
	if errors.Is(err, view.ErrFilterStale) {
		return "Ручные исключения устарели. Показан полный документ; сбросьте фильтры перед новой фильтрацией."
	}
	var filter *filterFailure
	if errors.As(err, &filter) {
		return filter.Error()
	}
	switch {
	case errors.Is(err, scripting.ErrBase64):
		return "Неверный Base64: проверьте алфавит, padding и конечную группу. Документ не изменён."
	case errors.Is(err, scripting.ErrResource):
		return "Lua превысил ресурс вычисления или памяти. Незавершённые изменения отменены."
	case errors.Is(err, scripting.ErrScript):
		var script *scripting.ScriptError
		if errors.As(err, &script) {
			return script.Error() + ". Незавершённые изменения отменены."
		}
		return "Ошибка Lua-скрипта. Незавершённые изменения отменены."
	case errors.Is(err, scripting.ErrAPI):
		return "Неверный вызов Lua editor API или файл скрипта. Проверьте руководство Lua; изменения отменены."
	case errors.Is(err, structured.ErrTreeStale):
		return "Дерево или XPath выдача устарели. Обновите структуру текущего документа."
	case errors.Is(err, structured.ErrXPath):
		return "Неверный XPath 1.0, namespace или неподдерживаемая функция. Внешние и пользовательские функции недоступны."
	case errors.Is(err, ErrShortcutConflict):
		return "Сочетание клавиш занято другой командой или операционной системой. Прежняя конфигурация сохранена."
	case errors.Is(err, session.ErrProfile):
		return "Настройки профиля повреждены или имеют неизвестную схему. Последняя проверенная настройка сохранена; требуется обследование файла настроек."
	case errors.Is(err, errLineNumber):
		return "Введите положительный номер исходной строки."
	case errors.Is(err, errLineAbsent):
		return "В документе нет строки с таким номером."
	case errors.Is(err, search.ErrReplacement):
		return "Неверный шаблон замены. Допустимы $1, ${name} и $$; проверьте, что указанные группы есть в выражении."
	case errors.Is(err, search.ErrInvalid):
		return "Неверный поисковый запрос или неподдерживаемое регулярное выражение. Проверьте синтаксис Go regexp; обратные ссылки и просмотр назад не поддерживаются."
	case errors.Is(err, search.ErrResource):
		return "Недостаточно подтверждённого ресурса для поиска. Освободите память и повторите."
	case errors.Is(err, session.ErrGenerationUncertain):
		return "Исход сохранения не установлен. Журнал и участники сохранены для обследования; повторная публикация заблокирована."
	case errors.Is(err, document.ErrReadOnly):
		return "Действие недоступно в текущем режиме просмотра или только для чтения."
	// Файл любой кодировки открывается, поэтому ошибки кодировки относятся не к
	// открытию, а к конкретной операции и получают отдельные сообщения.
	case errors.Is(err, errUTF16Tail):
		return "Неполная единица UTF-16 может находиться только в конце документа."
	case errors.Is(err, source.ErrBOM):
		return "Файл не содержит BOM, требуемого выбранной кодировкой."
	case errors.Is(err, source.ErrInvalidEncoding):
		return "Недопустимые байты или параметры кодировки; операция остановлена."
	case errors.Is(err, source.ErrUnrepresentable):
		return "Символ или недопустимый байт не представим в целевой кодировке; операция остановлена."
	case errors.Is(err, source.ErrStaleSource):
		return "Файл изменился во время открытия. Откройте его повторно."
	case errors.Is(err, worker.ErrNoMemory), errors.Is(err, worker.ErrUnproven), errors.Is(err, worker.ErrStaleMemory):
		return "Недостаточно подтверждённого ресурса для открытия. Освободите память и повторите."
	case errors.Is(err, worker.ErrResourceBlocked), errors.Is(err, worker.ErrIOStalled):
		return "Файловая операция не завершена. Требуется проверка её состояния."
	default:
		return "Не удалось открыть файл или выполнить действие. Проверьте путь и доступ."
	}
}

// RunDesktop — transport/control loop вне Qt-потока. Только один рабочий владелец
// выполняет I/O; Poll всегда продолжает принимать ACK, Close и ошибки. Native
// producer держит оставшиеся имена до OpenPathDone, CLI читает args по одному.
func RunDesktop(ctx context.Context, native *qt.Application, options DesktopOptions) (failure error) {
	if ctx == nil || native == nil || !filepath.IsAbs(options.BasePath) || !filepath.IsAbs(options.WorkerExecutable) {
		return ErrInvalid
	}
	budget := worker.DefaultBudget()
	if options.MemoryLimitBytes != 0 {
		budget.MemoryLimitBytes = options.MemoryLimitBytes
	}
	budget.MaxAllocationBytes = options.MaxWorkingBytes
	governor, err := worker.NewMemoryGovernor(budget)
	if err != nil {
		return err
	}
	logger, closeLog := openDesktopLog(options.LogPath)
	defer closeLog()
	logger.Info("запуск", "files", len(options.Startup.Paths), "browse", options.Startup.Browse, "read_only", options.Startup.ReadOnly,
		"memory_limit", budget.MemoryLimitBytes)
	defer func() {
		if failure != nil {
			logger.Error("завершение", "error", desktopLogError(failure))
		} else {
			logger.Info("завершение")
		}
	}()
	// Обычное закрытие прекращает допуск заданий и дожидается уже принятого.
	// Отмена родителя посреди State RPC оставляла неизвестный Close/Sync и
	// запрещала checkpoint при shutdown. Явный Stop по-прежнему действует
	// через appStop и отдельный контекст текущей операции.
	workCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	// Завершающие шаги (worker.Detached), ожидание ACK и drain закрытия не имеют
	// срока по часам. Их прерывает остановка задания пользователем (Esc во время
	// долгой операции) либо ответ «Да» на запрос при закрытии приложения.
	appStop, stopApp := context.WithCancel(context.Background())
	defer stopApp()
	workCtx = worker.WithStop(workCtx, appStop)
	client := qt.NewClient(native, appStop.Done())
	owner := &desktopOwner{options: options, client: client, governor: governor, index: NewOpenDocuments(), records: map[document.DocumentID]*desktopRecord{}, prompts: make(chan qt.Event, 1), uiStop: ctx, browse: make(chan desktopJob, 1), progress: make(chan DesktopEvent, 1)}
	owner.running = workCtx
	owner.stop = appStop
	owner.log = logger
	owner.styleResults = make(chan desktopStyleResult, 1)
	owner.searchResults = make(chan desktopSearchResult, 4)
	owner.exportResults = make(chan desktopExportResult, 1)
	owner.protection = newDesktopProtection(workCtx)
	jobs := make(chan desktopJob, 1)
	results := make(chan desktopResult, 1)
	finished := make(chan error, 1)
	go func() {
		err := Guard(0, Open, func() error {
			defer func() { cancel() }()
			for {
				select {
				case <-workCtx.Done():
					return nil
				case job := <-jobs:
					jobCtx, err := owner.nextContext(job.context)
					started := time.Now()
					result := desktopResult{job: job}
					if err == nil {
						err = Guard(owner.operation, Open, func() error {
							var err error
							if job.frame != nil {
								result.event, err = owner.editFrame(jobCtx, job)
							} else if job.action != 0 || job.resultRequest != nil || job.exportFallback != nil {
								result.event, err = owner.actionAndInput(jobCtx, job)
							} else {
								result.event, err = owner.open(jobCtx, job)
							}
							if err == nil {
								err = owner.refreshResultActuality(jobCtx)
							}
							return err
						})
					}
					result.failure = err
					result.tabs = len(owner.records)
					var nativeTimeout *qt.CallTimeoutError
					if errors.As(err, &nativeTimeout) {
						result.event.NativeTimeoutCommand = nativeTimeout.Command
					}
					var nativeFailure *qt.Error
					if errors.As(err, &nativeFailure) {
						result.event.NativeFailureStatus = uint32(nativeFailure.Status)
					}
					if err != nil {
						result.event.FailureNotice = desktopNotice(err)
					}
					result.event.Duration = time.Since(started)
					result.event.Action = job.action
					if record := owner.records[result.event.DocumentID]; record != nil {
						result.event.Revision = record.source.Document.Snapshot().Revision
						if record.editor != nil {
							result.event.View = record.editor.View.Snapshot()
							result.event.XOffset = record.xOffset
						} else if record.source.View != nil {
							result.event.View = record.source.View.Snapshot()
						}
					}
					select {
					case results <- result:
					case <-workCtx.Done():
						return nil
					}
				}
			}
		})
		err = errors.Join(err, Guard(0, Shutdown, owner.shutdown))
		finished <- err
	}()
	// Poll лишь снимает bounded native события. Длинный период умножал паузу
	// на последовательные ACK ввода; I/O и обслуживание workers остаются вне GUI.
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	observe := func(event DesktopEvent) {
		if options.Observe != nil {
			options.Observe(event)
		}
	}
	closing, busy, transportFailed := false, false, false
	initial, initialFinished := 0, 0
	var pending *desktopJob
	var pendingCancel *desktopJob
	var pendingCommand *desktopJob
	var pendingLine *desktopJob
	var busyFrame bool
	var busyAction uint64
	var controls = []desktopJob{{action: desktopInitialize}}
	var edits []desktopJob
	var token uint64
	notice := ""
	var failedCount uint64
	lastFailure := ""
	openDialog, enableOpen := false, true
	var explicitFormat *document.Format
	browseOpen := false
	lastFollow := time.Now()
	var cancelOperation context.CancelFunc
	// stopOperation прерывает и завершающие шаги текущего задания; его вызывает
	// Esc во время долгой операции (IOSnapshot.Overdue).
	var stopOperation context.CancelFunc
	defer func() {
		if cancelOperation != nil {
			cancelOperation()
		}
		if stopOperation != nil {
			stopOperation()
		}
	}()
	// pool читается циклом только после результата инициализации, записавшей owner.pool.
	var pool *worker.Pool
	overdueShown := false
	// closeQuestion — request ID открытого запроса прервать долгую операцию при
	// закрытии; closeAsked не повторяет запрос, пока ожидание не прекратится.
	var closeQuestion uint64
	closeAsked, closeWithdrawn := false, false
	// workerStates — последние записанные в журнал снимки workers.
	var workerStates []worker.SupervisorSnapshot
	lastWorkerLog := time.Now()
	var stopped <-chan error = finished
	contextDone := ctx.Done()
	budgetUpdates := options.BudgetUpdates
	var updates <-chan desktopUpdate
	var pendingUpdate *desktopUpdate
	var offeredUpdate update.Candidate
	var installer *update.Installer
	updateNotice := ""
	installQueued, installExit := false, false
	defer func() {
		if updates != nil {
			cancel()
			result := <-updates
			_ = result.installer.Discard()
		}
		_ = installer.Discard()
	}()
	var pendingBudget *uint64
	// pendingPanels — последнее не записанное в профиль состояние панелей.
	var pendingPanels []byte
	// Один batch внешнего запуска хранится до dispatch последнего пути.
	// Пока он занят, unbuffered transport ждёт вместо роста очереди/RAM.
	launchRequests := options.LaunchRequests
	var external *launch.Request
	var externalIndex int
	activateRequested := false
	controlRequests := map[uint64]uint32{}
	lastProtection := time.Now()
	for {
		dispatchTick := false
		incoming := launchRequests
		if external != nil || closing {
			incoming = nil
		}
		select {
		case result := <-updates:
			updates = nil
			updateNotice = ""
			if result.installer != nil {
				installer = result.installer
				installQueued = !closing
				logger.Info("установщик обновления проверен")
			} else if !closing {
				pendingUpdate = &result
				logger.Info("обновление", "status", result.status)
			}
		case request, ok := <-incoming:
			if !ok {
				launchRequests = nil
				continue
			}
			activateRequested = true
			if len(request.Paths) != 0 {
				external = &request
				externalIndex = 0
			}
		case progress := <-owner.progress:
			observe(progress)
		case styled := <-owner.styleResults:
			logger.Debug("подсветка", "kind", styled.kind, "document", styled.binding.DocumentID)
			if len(controls) < qt.QueueCapacity {
				copy := styled
				controls = append(controls, desktopJob{action: desktopStyleStatus, style: &copy})
			}
			observe(DesktopEvent{Kind: styled.kind, DocumentID: document.DocumentID(styled.binding.DocumentID), Revision: document.Revision(styled.binding.ExpectedRevision)})
		case searched := <-owner.searchResults:
			value := DesktopEvent{Kind: "SearchFinished", ResultSetID: searched.id, SearchCompleteness: string(searched.status)}
			value.SearchWorkers = owner.pool.Snapshots()
			if owner.searchActive.Add(-1) == 0 && owner.options.IndexingPolicy != nil {
				owner.options.IndexingPolicy.SetForeground(false)
			}
			if searches := owner.searchesPtr.Load(); searches != nil {
				searches.mu.Lock()
				if set := searches.sets[searched.id]; set != nil {
					value.SearchRows = set.state.Boundary.Rows
					value.SearchMatches = set.state.Boundary.Matches
				}
				searches.mu.Unlock()
			}
			observe(value)
			if searched.failure != nil {
				logger.Warn("поиск", "result_set", searched.id, "status", string(searched.status), "error", desktopLogError(searched.failure))
			}
			if searched.failure != nil && !errors.Is(searched.failure, context.Canceled) {
				notice = desktopNotice(searched.failure)
			}
		case exported := <-owner.exportResults:
			if exported.failure != nil {
				logger.Warn("экспорт", "result_set", exported.id, "error", desktopLogError(exported.failure))
			}
			observe(DesktopEvent{Kind: "ExportFinished", ResultSetID: exported.id})
			if exported.fallback != nil {
				if len(controls) < qt.QueueCapacity {
					controls = append(controls, desktopJob{exportFallback: exported.fallback})
				} else {
					notice = "Очередь действий занята. Повторите экспорт или копирование после завершения текущего действия."
				}
			} else if exported.notice != "" {
				notice = exported.notice
			} else if exported.failure != nil {
				notice = "Экспорт не завершён. Данные сохранены; откройте «Незавершённые экспорты» для продолжения."
				if errors.Is(exported.failure, platform.ErrExportTargetConflict) {
					notice = "Файл назначения уже существует. Экспорт его не перезаписал; сохранённый вывод требует решения в «Незавершённых экспортах»."
				}
			} else {
				notice = "Экспорт или копирование завершены."
			}
		case budget, ok := <-budgetUpdates:
			if !ok {
				budgetUpdates = nil
			} else {
				pendingBudget = &budget
			}
		case <-contextDone:
			closing = true
			if !busy {
				cancel()
			}
			contextDone = nil
		case err := <-stopped:
			failure = errors.Join(failure, err)
			if options.Startup.Wait && initialFinished < len(options.Startup.Paths) {
				failure = errors.Join(failure, context.Canceled)
			}
			if failure == nil && installExit {
				options.InstallUpdate(installer)
				installer = nil
			}
			observe(DesktopEvent{Kind: "Stopped"})
			return failure
		case result := <-results:
			if result.job.startupFile {
				initialFinished++
				if options.Startup.Wait {
					failure = errors.Join(failure, result.failure)
				}
			}
			if result.job.action == desktopFollowTick {
				// Долгий тик не может сразу запустить следующий и вытеснить
				// накопленные клавиши: период отсчитывается от завершения.
				lastFollow = time.Now()
			}
			if cancelOperation != nil {
				cancelOperation()
				cancelOperation = nil
			}
			if stopOperation != nil {
				stopOperation()
				stopOperation = nil
			}
			if result.job.action == desktopInitialize && result.failure == nil {
				pool = owner.pool
			}
			busy = false
			if closing {
				cancel()
			}
			if result.job.token != 0 {
				token = result.job.token
			}
			if result.job.installUpdate {
				installExit = result.failure == nil && result.event.Kind == "Exit"
				if !installExit {
					_ = installer.Discard()
					installer = nil
				}
			}
			if errors.Is(result.failure, context.Canceled) && !errors.Is(result.failure, worker.ErrIOStalled) && !errors.Is(result.failure, worker.ErrResourceBlocked) {
				result.event.Kind = "Cancelled"
			} else if result.failure != nil {
				if result.job.action == desktopInitialize {
					failure = errors.Join(failure, result.failure)
					closing = true
					cancel()
				}
				failedCount++
				lastFailure = desktopNotice(result.failure)
				result.event.Kind = "Failed"
			} else {
				switch result.event.Kind {
				case "OpenEncoding":
					format := result.event.Format
					explicitFormat = &format
					openDialog = true
				case "Exit":
					closing = true
					cancel()
				}
			}
			notice = "Готово"
			if failedCount != 0 {
				notice = fmt.Sprintf("Вкладок: %d. Ошибок: %d. %s", result.tabs, failedCount, lastFailure)
			} else if updateNotice != "" {
				notice = updateNotice
			}
			// Журнал после присвоения Kind: исход задания записывается вместе с ошибкой.
			desktopLogResult(logger, result)
			if result.event.Kind != "Initialized" {
				observe(result.event)
			}
		case <-ticker.C:
			dispatchTick = true
			if time.Since(lastWorkerLog) >= 250*time.Millisecond {
				workerStates = desktopLogWorkers(logger, pool, workerStates)
				lastWorkerLog = time.Now()
			}
			if overdue := desktopOverdue(pool); overdue != overdueShown {
				overdueShown = overdue
				if overdue {
					notice = "Операция выполняется дольше обычного. Esc — отменить."
				}
			}
			if time.Since(lastProtection) >= time.Second {
				owner.protection.observe(func(e DesktopEvent) {
					observe(e)
					if e.Kind == "ProtectionFailed" {
						notice = "Защита изменений не подтверждена. Ввод остановлен; данные сохранены для обследования."
					}
				})
				lastProtection = time.Now()
			}
			if !transportFailed {
				for i := 0; i < qt.QueueCapacity; i++ {
					event, ok, err := native.Poll()
					if err != nil {
						logger.Error("транспорт GUI", "error", desktopLogError(err))
						failure = errors.Join(failure, err)
						transportFailed = true
						closing = true
						cancel()
						break
					}
					if !ok {
						break
					}
					if event.Kind == qt.CheckUpdateEvent {
						if !closing && options.InstallUpdate != nil && options.UpdateVersion != "" && updates == nil && pendingUpdate == nil && installer == nil {
							offeredUpdate = update.Candidate{}
							updates = startUpdateCheck(workCtx, options.UpdateVersion)
							updateNotice = "Проверка обновлений UniEdit…"
							notice = updateNotice
						}
						continue
					}
					if event.Kind == qt.InstallUpdateEvent {
						if !closing && updates == nil && offeredUpdate.Tag() != "" {
							updates = startUpdateDownload(workCtx, offeredUpdate)
							offeredUpdate = update.Candidate{}
							updateNotice = "Скачивание установщика UniEdit…"
							notice = updateNotice
						}
						continue
					}
					if event.Kind == qt.Acknowledged {
						if closeQuestion != 0 && event.RequestID == closeQuestion && event.Status != qt.OK {
							// Панель занята другим диалогом: запрос повторяется следующим тиком.
							closeQuestion, closeAsked = 0, false
						}
						if command, ok := controlRequests[event.RequestID]; ok {
							delete(controlRequests, event.RequestID)
							if event.Status != qt.OK && !(command == qt.OpenDialogCommand && event.Status == qt.Busy) {
								failure = errors.Join(failure, &qt.Error{Status: event.Status})
								closing = true
								cancel()
							}
						}
						client.Deliver(event)
						continue
					}
					if event.Kind == qt.OpenPathEvent {
						path, err := qt.DecodeOpenPath(event)
						if closing {
							continue
						}
						if err != nil {
							notice = desktopNotice(err)
							if event.Arg1 != 0 {
								token = event.Arg1
							}
							continue
						}
						if pending != nil {
							failure = ErrInvalid
							closing = true
							cancel()
							continue
						}
						pending = &desktopJob{path: path, token: event.Arg1, browseOnly: browseOpen}
						continue
					}
					if event.Kind == qt.StructureEvent {
						request, err := qt.DecodeStructureRequest(event)
						if event.Payload != 0 {
							_ = qt.FreePayload(event.Payload)
						}
						if err != nil {
							notice = desktopNotice(err)
							continue
						}
						if len(controls) < qt.QueueCapacity {
							copy := request
							controls = append(controls, desktopJob{action: desktopStructureRequest, structureRequest: &copy})
						}
						continue
					}
					if event.Kind == qt.LineCommandEvent {
						if event.Payload != 0 || event.RequestID == 0 || pendingLine != nil {
							if event.Payload != 0 {
								_ = qt.FreePayload(event.Payload)
							}
							failure = ErrInvalid
							closing = true
							cancel()
							break
						}
						pendingLine = &desktopJob{action: desktopExecuteLineCommands, document: event.DocumentID, view: event.View, revision: event.Revision, generation: event.WindowGeneration, commandToken: event.RequestID, commandUpper: event.Arg0, commandBlocks: event.Arg1}
						continue
					}
					if event.Kind == qt.CommandEvent {
						if event.Payload != 0 || event.RequestID == 0 || pendingCommand != nil {
							if event.Payload != 0 {
								_ = qt.FreePayload(event.Payload)
							}
							failure = ErrInvalid
							closing = true
							cancel()
							continue
						}
						pendingCommand = &desktopJob{action: desktopExecuteCommand, document: event.DocumentID, view: event.View, revision: event.Revision, generation: event.WindowGeneration, commandToken: event.RequestID, commandUpper: event.Arg0, commandBlocks: event.Arg1}
						continue
					}
					if event.Kind == qt.PanelStateEvent {
						// Последнее состояние панелей записывается в профиль отдельным заданием;
						// промежуточные состояния до записи заменяются последним.
						data, err := qt.ReadPayload(event.Payload, 0, 64<<10)
						_ = qt.FreePayload(event.Payload)
						if err != nil {
							logger.Warn("состояние панелей", "error", desktopLogError(err))
						} else if !closing {
							pendingPanels = data
						}
						continue
					}
					if event.Kind == qt.DialogEvent && closeQuestion != 0 && event.RequestID == closeQuestion {
						closeQuestion, closeWithdrawn = 0, false
						if event.Payload != 0 {
							_ = qt.FreePayload(event.Payload)
						}
						logger.Info("закрытие: ответ на запрос", "abort", event.Arg1 == 1)
						if event.Arg1 == 1 {
							stopApp()
						}
						continue
					}
					if event.Kind == qt.DialogEvent || event.Kind == qt.SearchQueryEvent {
						select {
						case owner.prompts <- event:
						default:
							if event.Payload != 0 {
								_ = qt.FreePayload(event.Payload)
							}
							failure = ErrInvalid
							closing = true
							cancel()
						}
						continue
					}
					if event.Kind == qt.EditBeginEvent || event.Kind == qt.EditDataEvent || event.Kind == qt.EditEndEvent {
						// Owned edit payloads продолжают использовать прежний bounded путь.
						frame, decodeErr := qt.DecodeEditFrame(event)
						if decodeErr != nil {
							failure = decodeErr
							closing = true
							cancel()
							continue
						}
						if len(edits) >= qt.QueueCapacity {
							failure = ErrInvalid
							closing = true
							cancel()
							continue
						}
						edits = append(edits, desktopJob{document: event.DocumentID, view: event.View, revision: event.Revision, generation: event.WindowGeneration, frame: &frame})
						continue
					}
					if event.Kind == qt.ResultsEvent {
						request, decodeErr := qt.DecodeResultsRequest(event)
						if decodeErr != nil {
							notice = desktopNotice(decodeErr)
							continue
						}
						searches := owner.searchesPtr.Load()
						if searches == nil {
							continue
						}
						switch request.Action {
						case qt.ResultsPageAction:
							_ = searches.requestPage(request)
						case qt.ResultsCloseAction:
							_ = searches.closeSet(request)
						default:
							if len(controls) < qt.QueueCapacity {
								copy := request
								controls = append(controls, desktopJob{resultRequest: &copy})
							} else {
								notice = "Очередь действий занята. Повторите действие."
							}
						}
						continue
					}
					var snapshot *qt.ViewSnapshot
					if event.Kind == qt.ActionEvent {
						logger.Debug("действие", "action", event.Arg0, "arg", event.Arg1, "document", event.DocumentID, "busy", busy, "closing", closing)
					}
					if event.Kind == qt.ActionEvent && event.Payload != 0 {
						value, decodeErr := qt.DecodeViewSnapshot(event)
						if decodeErr != nil {
							logger.Error("действие: снимок вида", "action", event.Arg0, "error", desktopLogError(decodeErr))
							notice = desktopNotice(decodeErr)
							continue
						}
						snapshot = &value
						event.Payload = 0
					}
					if event.Payload != 0 {
						if err = qt.FreePayload(event.Payload); err != nil {
							failure = errors.Join(failure, err)
							closing = true
							cancel()
						}
					}
					if event.Kind != qt.ActionEvent {
						continue
					}
					if event.Arg0 == qt.CloseAction && event.View == 0 {
						// Закрытие не ждёт полного копирования большого источника: preparation
						// отменяется на ближайшей подтверждённой границе I/O, затем идёт drain.
						if owner.preparing.Load() != 0 {
							owner.cancelPreparing.Store(true)
						}
						if len(controls) < qt.QueueCapacity {
							controls = append(controls, desktopJob{action: qt.CloseAction})
						}
						continue
					}
					if closing {
						// Esc во время закрытия снова предлагает прервать долгую операцию,
						// если пользователь раньше выбрал ожидание.
						if event.Arg0 == qt.CancelAction && closeQuestion == 0 {
							closeAsked = false
						}
						continue
					}
					switch event.Arg0 {
					case qt.OpenBrowseAction:
						browseOpen = true
						explicitFormat = nil
						openDialog = true
					case qt.OpenAction:
						browseOpen = false
						explicitFormat = nil
						openDialog = true
					case qt.ShowLogAction:
						// Журнал открывается только на просмотр: в него продолжает писать
						// этот же процесс.
						switch {
						case options.LogPath == "":
							notice = "Журнал редактора не ведётся"
						case pending == nil:
							explicitFormat = nil
							pending = &desktopJob{path: filepath.Join(options.LogPath, "uniedit.log"), browseOnly: true, follow: true}
						}
					case qt.CancelAction:
						if exports := owner.exportsPtr.Load(); exports != nil {
							exports.cancelActive()
						}
						if searches := owner.searchesPtr.Load(); searches != nil {
							searches.cancelActive()
						}
						if busy && busyAction == 0 && !busyFrame && owner.preparing.Load() != 0 {
							owner.cancelPreparing.Store(true)
						} else if cancelOperation != nil && !busyFrame && busyAction != qt.PasteAction && busyAction != desktopFollowTick {
							// Esc поиска не отменяет независимую короткую проверку файла:
							// её Viewport owner иначе остаётся fenced до recovery поиска.
							cancelOperation()
						}
						// Долгую операцию Esc останавливает целиком, включая правку и
						// завершающие шаги: по сроку она сама не отменяется (worker.IOPolicy).
						if stopOperation != nil && desktopOverdue(pool) {
							logger.Warn("остановка долгой операции", "action", busyAction, "edit", busyFrame)
							cancelOperation()
							stopOperation()
						}
						pendingCancel = &desktopJob{action: qt.CancelAction, document: event.DocumentID, view: event.View, revision: event.Revision, generation: event.WindowGeneration}
					default:
						if event.Arg0 == qt.CloseTabAction && event.DocumentID == owner.preparing.Load() {
							owner.cancelPreparing.Store(true)
						}
						if (event.Arg0 == qt.NextPageAction || event.Arg0 == qt.PreviousPageAction || event.Arg0 == qt.NavigateAction || event.Arg0 == qt.SeekAction || event.Arg0 == qt.SelectAllAction || event.Arg0 == qt.GoToLineAction || event.Arg0 == qt.SelectPositionAction) && event.DocumentID == owner.preparing.Load() {
							select {
							case owner.browse <- desktopJob{arg: event.Arg1, action: event.Arg0, document: event.DocumentID, view: event.View, revision: event.Revision, generation: event.WindowGeneration}:
							default:
							}
							continue
						}
						if len(controls) < qt.QueueCapacity {
							controls = append(controls, desktopJob{action: event.Arg0, document: event.DocumentID, view: event.View, revision: event.Revision, generation: event.WindowGeneration, snapshot: snapshot, arg: event.Arg1})
						} else {
							notice = "Очередь действий занята. Повторите закрытие вкладки."
						}
					}
				}
			}
			if closing {
				// Закрытие не прерывает долгую операцию по сроку: пользователь решает,
				// прервать её или дождаться завершения.
				waiting := desktopCloseWaiting(pool)
				switch {
				case transportFailed:
				case waiting && closeQuestion == 0 && !closeAsked:
					receipt, err := client.Start(qt.Request{Kind: qt.DialogCommand, Arg0: 9}, []byte("Закрытие ожидает завершения долгой операции. Прервать её и закрыть приложение?"))
					if err == nil {
						closeQuestion, closeAsked = receipt.ID, true
						logger.Info("закрытие: запрос прервать долгую операцию")
					}
				case !waiting && closeQuestion != 0 && !closeWithdrawn:
					// Операция завершилась сама: открытый запрос больше не нужен.
					if _, err := client.Start(qt.Request{Kind: qt.CancelDialogCommand}, nil); err == nil {
						closeWithdrawn = true
					}
				case !waiting:
					closeAsked = false
				}
				continue
			}
			var request qt.Request
			var payload []byte
			kind := 0
			switch {
			case enableOpen:
				request = qt.Request{Kind: qt.GlobalActionsCommand, Arg0: uint64(1)<<qt.ProfileAction | uint64(1)<<qt.LineCommandsAction | uint64(1)<<qt.CommandAction | uint64(1)<<qt.OpenBrowseAction | uint64(1)<<qt.OpenAction | uint64(1)<<qt.NewAction | uint64(1)<<qt.OpenEncodingAction | uint64(1)<<qt.CancelAction | uint64(1)<<qt.FindFilesAction | uint64(1)<<qt.ExportRecoveryAction | uint64(1)<<qt.ShowLogAction}
				kind = 1
			case token != 0:
				request = qt.Request{Kind: qt.OpenPathDoneCommand, Arg0: token}
				kind = 2
			case openDialog:
				request = qt.Request{Kind: qt.OpenDialogCommand}
				kind = 3
			case pendingUpdate != nil:
				request = qt.Request{Kind: qt.UpdateResultCommand, Arg0: pendingUpdate.status}
				payload = []byte(pendingUpdate.candidate.Tag())
				kind = 5
			case notice != "":
				request = qt.Request{Kind: qt.NoticeCommand}
				payload = []byte(notice)
				kind = 4
			}
			if kind != 0 {
				if receipt, err := client.Start(request, payload); err == nil {
					controlRequests[receipt.ID] = request.Kind
					switch kind {
					case 1:
						enableOpen = false
					case 2:
						token = 0
					case 3:
						openDialog = false
					case 4:
						notice = ""
					case 5:
						offeredUpdate = pendingUpdate.candidate
						pendingUpdate = nil
						notice = "Готово"
					}
				} else if !qt.IsStatus(err, qt.Busy) {
					failure = errors.Join(failure, err)
					closing = true
					cancel()
				}
			}
		}
		// Завершение Begin/Data сразу допускает следующий уже принятый frame.
		// Привязка dispatch к GUI polling добавляла полный тик к каждому шагу
		// одной буквы, хотя ни native очередь, ни State больше не были заняты.
		if !closing && !busy && !enableOpen && (dispatchTick || len(edits) > 0) {
			var job desktopJob
			ready := true
			switch {
			case pendingCancel != nil:
				job = *pendingCancel
				pendingCancel = nil
			case len(edits) > 0:
				job = edits[0]
				edits = edits[1:]
			case pendingLine != nil:
				job = *pendingLine
				pendingLine = nil
			case pendingCommand != nil:
				job = *pendingCommand
				pendingCommand = nil
			case pendingBudget != nil:
				job = desktopJob{action: desktopReproject, arg: *pendingBudget}
				pendingBudget = nil
			case pendingPanels != nil:
				job = desktopJob{action: desktopPanelState, panelState: pendingPanels}
				pendingPanels = nil
			case time.Since(lastFollow) >= 250*time.Millisecond:
				// Поток стрелок/прокрутки не должен вытеснять слежение бесконечно.
				job.action = desktopFollowTick
				lastFollow = time.Now()
			case len(controls) > 0:
				job = controls[0]
				controls = controls[1:]
			case installQueued:
				job = desktopJob{action: qt.CloseAction, installUpdate: true}
				installQueued = false
			case activateRequested:
				job.action = desktopActivate
				activateRequested = false
			case pending != nil:
				job = *pending
				pending = nil
			case initial < len(options.Startup.Paths):
				job.path = options.Startup.Paths[initial]
				job.browseOnly = options.Startup.Browse
				job.startupFile = true
				initial++
			case external != nil:
				job.path = external.Paths[externalIndex]
				job.browseOnly = external.Browse
				job.readOnlyOnOpen = external.ReadOnly
				externalIndex++
				if externalIndex == len(external.Paths) {
					external = nil
				}
			case owner.indexActive.Load() && owner.searchActive.Load() == 0:
				job.action = desktopIndexTick
			default:
				ready = false
			}
			if ready {
				if job.action == 0 && job.frame == nil && job.resultRequest == nil {
					notice = "Открытие файла…"
				}
				if job.path != "" {
					job.format = explicitFormat
				}
				var jobStop context.Context
				jobStop, stopOperation = desktopJobContext(appStop)
				job.context, cancelOperation = desktopJobContext(worker.WithStop(workCtx, jobStop))
				if job.action != desktopFollowTick && job.action != desktopIndexTick {
					logger.Debug("задание начато", "action", job.action, "document", job.document, "edit", job.frame != nil)
				}
				jobs <- job
				busy = true
				busyFrame = job.frame != nil
				busyAction = job.action
			}
		}
	}
}

// desktopOverdue сообщает, что запуск или файловый шаг одного из workers идёт
// дольше FileBudget; nil pool до инициализации даёт false.
func desktopOverdue(pool *worker.Pool) bool {
	if pool == nil {
		return false
	}
	for _, state := range pool.Snapshots() {
		if state.IO.Overdue && state.IO.Phase == worker.RunningPhase {
			return true
		}
	}
	return false
}

// desktopCloseWaiting сообщает, что закрытие ждёт долгую операцию: шаг идёт дольше
// FileBudget либо процесс после отмены не подтвердил выход.
func desktopCloseWaiting(pool *worker.Pool) bool {
	if desktopOverdue(pool) {
		return true
	}
	if pool == nil {
		return false
	}
	for _, state := range pool.Snapshots() {
		if state.Alive && state.Stalled {
			return true
		}
	}
	return false
}

// String не раскрывает опции/пути при обычной диагностике структуры.
func (o DesktopOptions) String() string {
	return fmt.Sprintf("DesktopOptions(files=%d)", len(o.Startup.Paths))
}

// GoString возвращает безопасное описание o без путей и опций; I/O не выполняется.
func (o DesktopOptions) GoString() string { return o.String() }

// desktopJobContext передаёт владение cancel одному transport loop до результата
// задания или выхода RunDesktop; callback остаётся доступным для пользовательского Esc.
func desktopJobContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithCancel(parent)
}
