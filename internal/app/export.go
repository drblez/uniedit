package app

import (
	"context"
	"errors"
	"fmt"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// ResultExportConfig связывает immutable result prefix с private export metadata
// и одной scoped worker capability. Ресурсный допуск/Close всех файлов — у caller.
type ResultExportConfig struct {
	// Plan фиксирует boundary/полноту/выбор/источники/назначение до temp записи.
	Plan result.ExportPlan
	// Registry сохраняет pin независимо от native панели; Definition — immutable UEXP.
	Registry   *result.ExportRegistry
	Definition document.PageBackend
	// Journal хранит UEX1, Target владеет output temp и его exclusive OS lease.
	Journal *result.ExportJournal
	Target  *worker.RemoteExportTarget
	// Store/Ledger открыты readonly на точных Plan boundaries, не на текущих данных поиска.
	Store  *result.Store
	Ledger *result.Ledger
	// Selection нужен только выбранному набору; reader уже проверил hash/порядок.
	Selection *result.ExportSelectionReader
	// Checkpointed получает только durable metadata после Sync journal. Callback
	// должен быстро возвращаться; nil отключает наблюдение, I/O/текст не передаются.
	Checkpointed func(result.ExportCheckpoint)
}

// ResultExportFiles реализует result.ExportIO через controlled worker ports.
// Объект использует один coordinator последовательно; публичные методы не читают
// актуальный source document и не выполняют прямых файловых syscalls контроллера.
type ResultExportFiles struct {
	config ResultExportConfig
	// sourceID/name кэшируют только последнее immutable имя, не каталог всех файлов.
	sourceID uint64
	name     string
}

// readExportDefinition читает bounded UEXP metadata из private worker backend.
func readExportDefinition(ctx context.Context, file document.PageBackend) (result.ExportPlan, error) {
	size, err := file.Size(ctx)
	if err != nil {
		return result.ExportPlan{}, err
	}
	if size < 40 || size > 256<<10 {
		return result.ExportPlan{}, result.ErrExportRecovery
	}
	data := make([]byte, size)
	for offset := uint64(0); offset < size; {
		end := min(size, offset+(64<<10))
		n, err := file.ReadAt(ctx, data[offset:end], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return result.ExportPlan{}, err
		}
		if uint64(n) != end-offset {
			return result.ExportPlan{}, result.ErrExportRecovery
		}
		offset = end
	}
	return result.DecodeExportPlan(data)
}

// NewResultExportFiles проверяет config/definition/identity до запуска Export.
// ctx ограничивает чтение metadata. Возвращает адаптер либо ошибку подмены/I/O;
// файлы/Target заимствуются, caller закрывает их только после окончания Run/Wait.
func NewResultExportFiles(ctx context.Context, config ResultExportConfig) (*ResultExportFiles, error) {
	if ctx == nil || config.Registry == nil || config.Definition == nil || config.Journal == nil || config.Target == nil || config.Store == nil || config.Ledger == nil || !config.Plan.Selection.All && config.Selection == nil {
		return nil, result.ErrInvalid
	}
	f := &ResultExportFiles{config: config}
	if err := f.checkPlan(ctx, config.Plan, false); err != nil {
		return nil, err
	}
	return f, nil
}

// checkPlan связывает immutable definition, registry и exact readonly prefixes.
func (f *ResultExportFiles) checkPlan(ctx context.Context, plan result.ExportPlan, retained bool) error {
	if f == nil || plan != f.config.Plan {
		return result.ErrExportRecovery
	}
	entry, err := f.config.Registry.Entry(ctx, plan.ExportID)
	if err != nil {
		return err
	}
	if entry.Store != plan.Store || retained && entry.Released {
		return result.ErrExportRecovery
	}
	stored, err := readExportDefinition(ctx, f.config.Definition)
	if err != nil {
		return err
	}
	if stored != plan || f.config.Store.Identity() != plan.Store || f.config.Store.Boundary() != plan.Boundary || f.config.Ledger.Identity() != plan.Store || f.config.Ledger.Boundary() != plan.SourceLedger {
		return result.ErrExportRecovery
	}
	return nil
}

// Pin подтверждает уже durable удержание plan до создания Export checkpoint.
// ctx ограничивает чтение; повтор для того же ExportID идемпотентен, Released не возрождается.
func (f *ResultExportFiles) Pin(ctx context.Context, plan result.ExportPlan) error {
	return f.checkPlan(ctx, plan, true)
}

// VerifyPins проверяет definition, frozen store/ledger и retained registry.
// ctx задаёт сроки; отказ запрещает дописывать temp. Selection проверен при Open reader.
func (f *ResultExportFiles) VerifyPins(ctx context.Context, plan result.ExportPlan) error {
	return f.checkPlan(ctx, plan, true)
}

// Objects возвращает проверенные identities/размер и физическую quiescence owner.
// ctx ограничивает stat; false Quiescent запрещает усечение и cleanup.
func (f *ResultExportFiles) Objects(ctx context.Context) (result.ExportObjects, error) {
	point, err := f.config.Target.Objects(ctx)
	if err != nil {
		return result.ExportObjects{}, err
	}
	return result.ExportObjects{Directory: point.Directory, TransactionDirectory: point.TransactionDirectory, Temp: point.Temp, TempBytes: point.Bytes, Quiescent: f.config.Target.Quiescent()}, nil
}

// ReadAt читает data в offset bytes из собственного temp через worker; возвращает bytes/EOF/error.
func (f *ResultExportFiles) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	return f.config.Target.ReadAt(ctx, data, offset)
}

// WriteAt заимствует data≤256 КиБ до ответа; offset неотрицательный. Возвращает bytes/error.
func (f *ResultExportFiles) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	return f.config.Target.WriteAt(ctx, data, offset)
}

// Truncate уменьшает только собственный temp до length после доказанной quiescence.
// ctx задаёт deadline; неподтверждённый физический owner запрещает вызов.
func (f *ResultExportFiles) Truncate(ctx context.Context, length uint64) error {
	if !f.config.Target.Quiescent() {
		return result.ErrExportRecovery
	}
	return f.config.Target.Shrink(ctx, length)
}

// Sync закрепляет temp/каталоги через worker перед продвижением checkpoint.
// ctx ограничивает I/O; возвращает ошибку durability без подтверждения новой точки.
func (f *ResultExportFiles) Sync(ctx context.Context) error { return f.config.Target.Sync(ctx) }

// CloseTemp закрывает writable handle в пределах ctx, сохраняя OS lease.
// Возвращает ошибку Close; поздний I/O не считается завершённым по таймауту.
func (f *ResultExportFiles) CloseTemp(ctx context.Context) error {
	return f.config.Target.CloseTemp(ctx)
}

// SaveCheckpoint проверяет связь data с plan и атомарно публикует их в private journal.
// ctx задаёт запись/Sync; ошибочный/чужой checkpoint не изменяет журнал.
func (f *ResultExportFiles) SaveCheckpoint(ctx context.Context, data []byte) error {
	point, err := result.DecodeExportCheckpoint(data)
	if err != nil {
		return err
	}
	if point.Plan != f.config.Plan {
		return result.ErrExportRecovery
	}
	if err := f.config.Journal.Save(ctx, data); err != nil {
		return err
	}
	if f.config.Checkpointed != nil {
		f.config.Checkpointed(point)
	}
	return nil
}

// LoadCheckpoint возвращает owned UEX1 bytes после CRC/schema проверки внешних слотов.
// ctx управляет чтением; отсутствующая/повреждённая точка не заменяется новой автоматически.
func (f *ResultExportFiles) LoadCheckpoint(ctx context.Context) ([]byte, error) {
	return f.config.Journal.Load(ctx)
}

// SelectedRow возвращает один store row ID по ordinal без загрузки полного выбора.
// ctx задаёт I/O; другой selection/выход за границы отклоняется reader.
func (f *ResultExportFiles) SelectedRow(ctx context.Context, selection result.ExportSelection, ordinal uint64) (uint64, error) {
	if selection != f.config.Plan.Selection || selection.All || f.config.Selection == nil {
		return 0, result.ErrExportRecovery
	}
	return f.config.Selection.Row(ctx, ordinal)
}

// SourceName возвращает immutable имя sourceID из frozen ledger, а не из текущего UI.
// ctx задаёт I/O; новый несохранённый документ имеет стабильное имя с DocumentID.
func (f *ResultExportFiles) SourceName(ctx context.Context, sourceID uint64) (string, error) {
	if sourceID == f.sourceID {
		return f.name, ctx.Err()
	}
	source, err := f.config.Ledger.ReadSource(ctx, sourceID)
	if err != nil {
		return "", err
	}
	name := source.DisplayName
	if name == "" {
		name = source.Target.Path
	}
	if name == "" {
		name = fmt.Sprintf("Документ %d", source.Target.Version.DocumentID)
	}
	f.sourceID, f.name = sourceID, name
	return name, nil
}

// exportEvidence переводит только подтверждённые scalar поля checkpoint для worker.
func exportEvidence(point result.ExportCheckpoint) platform.ExportTargetEvidence {
	return platform.ExportTargetEvidence{Directory: point.Directory, TransactionDirectory: point.TransactionDirectory, Temp: point.Temp, Bytes: point.ConfirmedOutputBytes, SHA256: point.PrefixSHA256}
}

// Publish выполняет no-clobber вывод point; ctx ограничивает файловые шаги.
// Даже установленная публикация с ошибкой остаётся Publishing для обследования.
func (f *ResultExportFiles) Publish(ctx context.Context, point result.ExportCheckpoint) error {
	if point.Plan != f.config.Plan {
		return result.ErrExportRecovery
	}
	status, err := f.config.Target.Publish(ctx, exportEvidence(point))
	if err != nil {
		return err
	}
	if status != platform.SavePublished {
		return result.ErrExportRecovery
	}
	return nil
}

// Published проверяет полный hash/identity либо доказанное отсутствие destination.
// ctx задаёт отмену; чужая версия даёт ошибку, а не разрешение повторного Publish.
func (f *ResultExportFiles) Published(ctx context.Context, point result.ExportCheckpoint) (bool, error) {
	if point.Plan != f.config.Plan {
		return false, result.ErrExportRecovery
	}
	return f.config.Target.Published(ctx, exportEvidence(point))
}

// SyncPublished подтверждает durable файл/каталог через scoped worker evidence.
// ctx задаёт deadline; возвращает ошибку, при которой Published не фиксируется.
func (f *ResultExportFiles) SyncPublished(ctx context.Context) error {
	return f.config.Target.SyncPublished(ctx)
}

// ReleasePins снимает только pin plan после подтверждённого успеха/DiscardOwn.
// ctx задаёт cleanup/Sync. Повтор Released идемпотентен; неизвестная публикация
// сохраняет удержание и данные. Source/result payload не удаляются этим методом.
func (f *ResultExportFiles) ReleasePins(ctx context.Context, plan result.ExportPlan) error {
	if plan != f.config.Plan {
		return result.ErrExportRecovery
	}
	entry, err := f.config.Registry.Entry(ctx, plan.ExportID)
	if err != nil {
		return err
	}
	if entry.Store != plan.Store {
		return result.ErrExportRecovery
	}
	if entry.Released {
		return nil
	}
	data, err := f.config.Journal.Load(ctx)
	if err != nil {
		return err
	}
	point, err := result.DecodeExportCheckpoint(data)
	if err != nil || point.Plan != plan {
		return errors.Join(result.ErrExportRecovery, err)
	}
	if point.Stage == "Published" {
		published, err := f.config.Target.Published(ctx, exportEvidence(point))
		if err != nil {
			return err
		}
		if !published {
			return result.ErrExportRecovery
		}
	} else if point.Stage != "Discarded" {
		return result.ErrExportRecovery
	}
	if err = f.config.Target.DiscardOwn(ctx, exportEvidence(point)); err != nil {
		return err
	}
	return f.config.Registry.Release(ctx, plan.ExportID)
}

// DiscardOwn удаляет только проверенных private участников point после quiescence.
// ctx управляет cleanup; результат поиска/файл назначения и удержание не удаляются здесь.
func (f *ResultExportFiles) DiscardOwn(ctx context.Context, point result.ExportCheckpoint) error {
	if point.Plan != f.config.Plan || !f.config.Target.Quiescent() {
		return result.ErrExportRecovery
	}
	return f.config.Target.DiscardOwn(ctx, exportEvidence(point))
}
