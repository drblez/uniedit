package document

import "sync"

// Mode задаёт право/буферизацию: Browse — исходник без правок, EditFull —
// весь root в Scintilla, EditWindowed — рабочее окно того же root/history.
type Mode string

// Режимы: Browse — чтение источника, EditFull — полный буфер,
// EditWindowed — ограниченная проекция общего редактируемого root.
const (
	Browse       Mode = "Browse"
	EditFull     Mode = "EditFull"
	EditWindowed Mode = "EditWindowed"
)

// Valid сообщает, равен ли mode Browse, EditFull или EditWindowed.
// Возвращает false для пустого/неизвестного режима; метаданные не меняет.
func (mode Mode) Valid() bool { return mode == Browse || mode == EditFull || mode == EditWindowed }

// Encoding — точное имя поддержанной кодировки: UTF8, UTF16LE/BE, CP1251/1252,
// KOI8R и CP866. Автоисправление неверных байтов не входит в её семантику.
type Encoding string

// Поддержанные кодировки: UTF8, UTF16LE/BE, однобайтные CP1251/1252, KOI8R и CP866.
const (
	UTF8    Encoding = "UTF-8"
	UTF16LE Encoding = "UTF-16LE"
	UTF16BE Encoding = "UTF-16BE"
	CP1251  Encoding = "Windows-1251"
	CP1252  Encoding = "Windows-1252"
	KOI8R   Encoding = "KOI8-R"
	CP866   Encoding = "CP866"
)

// EOL — терминатор нового ввода: LF (\n), CRLF (\r\n), CR (\r).
// Исходные смешанные окончания хранятся в pieces и не заменяются автоматически.
type EOL string

// Окончания нового ввода: LF — \n, CRLF — \r\n, CR — \r.
const (
	LF   EOL = "LF"
	CRLF EOL = "CRLF"
	CR   EOL = "CR"
)

// Format задаёт Encoding текста, наличие BOM и InsertionEOL нового ввода.
// BOM обязателен для UTF-16 и запрещён для legacy; Validate проверяет сочетание.
// Изменение Format root требует явного преобразования, не смены проекции.
type Format struct {
	Encoding     Encoding
	BOM          bool
	InsertionEOL EOL
}

// Validate проверяет format: поддержанную Encoding и InsertionEOL, BOM
// обязателен для UTF-16 и запрещён для legacy. Возвращает ErrInvalid при
// нарушении, иначе nil; декодирование/проверка конкретного текста здесь не выполняются.
func (format Format) Validate() error {
	if format.InsertionEOL != LF && format.InsertionEOL != CRLF && format.InsertionEOL != CR {
		return ErrInvalid
	}
	switch format.Encoding {
	case UTF8:
		return nil
	case UTF16LE, UTF16BE:
		if !format.BOM {
			return ErrInvalid
		}
		return nil
	case CP1251, CP1252, KOI8R, CP866:
		if format.BOM {
			return ErrInvalid
		}
		return nil
	default:
		return ErrInvalid
	}
}

// RecoveryState отражает защиту: NoRecovery — базы нет, PreparingBase — строится,
// Protected — устойчивый WAL подтверждён, Lagging — защита отстаёт,
// ProtectionFailed — отказ защиты; это не признак успешного пользовательского Save.
type RecoveryState string

// Статусы защиты: NoRecovery — нет базы, PreparingBase — копирование базы,
// Protected — подтверждён WAL, Lagging — защита отстаёт, ProtectionFailed — отказ.
const (
	NoRecovery       RecoveryState = "None"
	PreparingBase    RecoveryState = "PreparingBase"
	Protected        RecoveryState = "Protected"
	Lagging          RecoveryState = "Lagging"
	ProtectionFailed RecoveryState = "ProtectionFailed"
)

// Valid возвращает true для NoRecovery/PreparingBase/Protected/Lagging/
// ProtectionFailed; неизвестный state не может стать состоянием восстановления.
func (state RecoveryState) Valid() bool {
	return state == NoRecovery || state == PreparingBase || state == Protected || state == Lagging || state == ProtectionFailed
}

// DocumentOptions задаёт ID/RootID/HistoryID/SourceID, Mode, Format, Recovery
// и ReadOnly при создании метаданных. ID/RootID ненулевые; SourceID=0 — новый
// буфер; HistoryID=0 разрешён лишь Browse до подготовки базы. Формат и enum
// проверяются NewDocument; фактические страницы обязан проверить caller.
type DocumentOptions struct {
	ID        DocumentID
	RootID    RootID
	HistoryID HistoryID
	SourceID  uint64
	Mode      Mode
	Format    Format
	Recovery  RecoveryState
	// ReadOnly запрещает мутации независимо от способа отображения документа.
	// В сеансе флаг сохраняется как BufferPreferences.ReadOnly.
	ReadOnly bool
}

// DocumentSnapshot — копия метаданных одной Revision. ID/RootID/HistoryID
// связывают документ с immutable root и общей историей, SourceID — исходник
// (ноль для нового буфера). Mode выбирает проекцию/право, Format — сериализацию,
// Dirty сравнивает root/format с savepoint, SaveRevision — последний
// подтверждённый Save, Recovery — независимый статус локальной защиты.
type DocumentSnapshot struct {
	ID           DocumentID
	RootID       RootID
	HistoryID    HistoryID
	SourceID     uint64
	Revision     Revision
	Mode         Mode
	Format       Format
	Dirty        bool
	SaveRevision Revision
	Recovery     RecoveryState
}

// Document хранит метаданные единственного дискового root/history.
// Native текст, курсор и выделение принадлежат отдельной проекции View.
type Document struct {
	// mu защищает state и savepoint; reservation удерживает подготовленную публикацию.
	mu          sync.RWMutex
	state       DocumentSnapshot
	reservation *publicationReservation
	// commitUncertain запрещает новые правки после неподтверждённого durable Commit.
	commitUncertain bool
	// savedRoot/savedFormat образуют подтверждённый savepoint для вычисления dirty.
	savedRoot   RootID
	savedFormat Format
	// readOnly — право пользовательской записи, отдельное от Full/Windowed.
	readOnly bool
}

// NewDocument создаёт метаданные options с revision/save revision 1.
// ID/RootID ненулевые; Format/Mode/Recovery валидны. Edit требует HistoryID
// и подготовленную recovery базу, SourceID=0 допускает новый буфер. Возвращает
// новый Document либо ErrInvalid; наличие/CRC root проверяет вызывающий до вызова.
func NewDocument(options DocumentOptions) (*Document, error) {
	if options.ID == 0 || options.RootID == 0 || !options.Mode.Valid() ||
		options.Format.Validate() != nil || !options.Recovery.Valid() {
		return nil, ErrInvalid
	}
	if options.Mode != Browse && (options.HistoryID == 0 || options.Recovery == NoRecovery || options.Recovery == PreparingBase) {
		return nil, ErrInvalid
	}
	return &Document{state: DocumentSnapshot{ID: options.ID, RootID: options.RootID,
		HistoryID: options.HistoryID, SourceID: options.SourceID, Mode: options.Mode,
		Format: options.Format, Revision: 1, SaveRevision: 1, Recovery: options.Recovery},
		savedRoot: options.RootID, savedFormat: options.Format, readOnly: options.ReadOnly}, nil
}

// IsReadOnly возвращает true, если запрещены пользовательские изменения и Save.
// Метод не обращается к диску; Browse дополнительно запрещает мутации своим Mode.
func (doc *Document) IsReadOnly() bool { doc.mu.RLock(); defer doc.mu.RUnlock(); return doc.readOnly }

// SetReadOnly устанавливает запрет правок из enabled, сохраняя root/history/dirty.
// Возвращает ErrBusy во время публикации транзакции; флаг сохраняется отдельно
// в BufferPreferences сеанса и не является изменением текста или undo-группой.
func (doc *Document) SetReadOnly(enabled bool) error {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	if doc.reservation != nil {
		return ErrBusy
	}
	doc.readOnly = enabled
	return nil
}

// Snapshot возвращает согласованную копию метаданных doc без I/O и текста.
// Результат принадлежит вызывающему, изменение копии не меняет документ.
func (doc *Document) Snapshot() DocumentSnapshot {
	doc.mu.RLock()
	defer doc.mu.RUnlock()
	return doc.state
}

// SetMode принимает mode Browse/EditFull/EditWindowed и меняет только проекцию
// метаданных, сохраняя root/revision/dirty. Возвращает ErrBusy при reservation,
// ErrCommitUncertain при попытке Edit после спорного Commit, ErrInvalid для
// режима без готовой history/recovery, иначе nil; native проекцию создаёт caller.
func (doc *Document) SetMode(mode Mode) error {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	if doc.reservation != nil {
		return ErrBusy
	}
	if doc.commitUncertain && mode != Browse {
		return ErrCommitUncertain
	}
	if !mode.Valid() || (mode != Browse && (doc.state.HistoryID == 0 || doc.state.Recovery == PreparingBase || doc.state.Recovery == NoRecovery)) {
		return ErrInvalid
	}
	doc.state.Mode = mode
	return nil
}

// SetRecovery принимает проверенный state и обновляет статус защиты.
// Edit не допускает NoRecovery/PreparingBase. Возвращает ErrCommitUncertain
// при попытке скрыть ProtectionFailed после спорного Commit, ErrInvalid
// при неверном состоянии, иначе nil; WAL Sync вызывающий подтверждает отдельно.
func (doc *Document) SetRecovery(state RecoveryState) error {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	if doc.commitUncertain && state != ProtectionFailed {
		return ErrCommitUncertain
	}
	if !state.Valid() || (doc.state.Mode != Browse && (state == NoRecovery || state == PreparingBase)) {
		return ErrInvalid
	}
	doc.state.Recovery = state
	return nil
}

// Apply публикует только уже подготовленный root. Формат является частью
// его immutable метаданных; I/O и подготовка истории выполняются до этого шага.
// Apply принимает expected текущей ревизии, ненулевой next подготовленного
// root и его format. Возвращает stale/read-only/Busy/CommitUncertain/invalid/
// overflow либо nil после смены root/format/revision и пересчёта dirty.
// Повтор того же root с тем же format не создаёт новую ревизию.
func (doc *Document) Apply(expected Revision, next RootID, format Format) error {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	if doc.commitUncertain {
		return ErrCommitUncertain
	}
	if doc.reservation != nil {
		return ErrBusy
	}
	if expected != doc.state.Revision {
		return ErrStale
	}
	if doc.state.Mode == Browse || doc.readOnly {
		return ErrReadOnly
	}
	if next == 0 || format.Validate() != nil || (next == doc.state.RootID && format != doc.state.Format) {
		return ErrInvalid
	}
	if next == doc.state.RootID {
		return nil
	}
	revision, err := doc.state.Revision.Next()
	if err != nil {
		return err
	}
	doc.state.RootID, doc.state.Format, doc.state.Revision = next, format, revision
	doc.state.Dirty = next != doc.savedRoot || format != doc.savedFormat
	return nil
}

// MarkSaved принимает снимок именно сериализованной версии, а не текущего окна.
// Поздние правки остаются dirty; старое подтверждение не сдвигает savepoint назад.
// MarkSaved принимает saved той версии, байты которой полностью опубликованы
// и Sync подтверждён. Возвращает ErrStale при другой привязке/невалидном формате/
// нулевой, будущей или более старой save revision, иначе nil и новый savepoint.
// Более поздние правки doc остаются dirty; сама запись здесь не выполняется.
func (doc *Document) MarkSaved(saved DocumentSnapshot) error {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	return doc.markSavedLocked(saved)
}

// BindSavedSource фиксирует Save As вместе с savepoint. Позднее завершение Save
// прежнего пути не может объявить текущую привязку сохранённой.
// BindSavedSource принимает expectedSource прежней привязки, ненулевой
// newSource и saved опубликованной версии. Возвращает ErrInvalid для нулевого
// нового ID, ErrStale при сменившейся привязке/savepoint, иначе nil и атомарно
// обновляет savepoint/SourceID. Пользовательский файл здесь не открывается.
func (doc *Document) BindSavedSource(expectedSource, newSource uint64, saved DocumentSnapshot) error {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	if newSource == 0 {
		return ErrInvalid
	}
	if doc.state.SourceID != expectedSource || saved.SourceID != expectedSource {
		return ErrStale
	}
	if err := doc.markSavedLocked(saved); err != nil {
		return err
	}
	doc.state.SourceID = newSource
	return nil
}

// markSavedLocked проверяет привязку saved и монотонность savepoint под mu;
// обновляет savedRoot/savedFormat/SaveRevision и вычисляет dirty текущей версии.
func (doc *Document) markSavedLocked(saved DocumentSnapshot) error {
	if saved.ID != doc.state.ID || saved.SourceID != doc.state.SourceID || saved.RootID == 0 || saved.Format.Validate() != nil ||
		saved.Revision == 0 || saved.Revision > doc.state.Revision || saved.Revision < doc.state.SaveRevision {
		return ErrStale
	}
	doc.savedRoot, doc.savedFormat = saved.RootID, saved.Format
	doc.state.SaveRevision = saved.Revision
	doc.state.Dirty = doc.state.RootID != doc.savedRoot || doc.state.Format != doc.savedFormat
	return nil
}

// AdoptPreparedBase используется после проверенного clone/потоковой подготовки.
// Смена источника адресации инвалидирует старые позиции, но не создаёт текстовую правку.
// AdoptPreparedBase принимает expected прежней ревизии, проверенные ненулевые
// root/history и mode EditFull/EditWindowed. Допустим только чистый Browse без
// старой history и готовой защиты. Возвращает stale/Busy/CommitUncertain/invalid/
// overflow либо nil после установки Protected и нового savepoint, без dirty-правки.
func (doc *Document) AdoptPreparedBase(expected Revision, root RootID, history HistoryID, mode Mode) error {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	if doc.commitUncertain {
		return ErrCommitUncertain
	}
	if doc.reservation != nil {
		return ErrBusy
	}
	if doc.state.Revision != expected {
		return ErrStale
	}
	if root == 0 || history == 0 || (mode != EditFull && mode != EditWindowed) || doc.state.Mode != Browse || doc.state.Dirty || doc.state.HistoryID != 0 ||
		(doc.state.Recovery != PreparingBase && doc.state.Recovery != NoRecovery) {
		return ErrInvalid
	}
	revision, err := doc.state.Revision.Next()
	if err != nil {
		return err
	}
	doc.state.RootID, doc.state.HistoryID, doc.state.Mode = root, history, mode
	doc.state.Revision, doc.state.SaveRevision, doc.state.Recovery = revision, revision, Protected
	doc.savedRoot, doc.savedFormat = root, doc.state.Format
	return nil
}

// RestoreDocument создаёт метаданные уже проверенного recovery root/history.
// state содержит восстановленную revision и dirty, savedRoot/savedFormat —
// подтверждённый снимок последнего Save, readOnly — сохранённое право записи.
// Возвращает новый Document либо ErrInvalid при противоречивых полях. Проверка
// CRC/hash и доступности страниц должна предшествовать вызову; файлов здесь нет.
func RestoreDocument(state DocumentSnapshot, savedRoot RootID, savedFormat Format, readOnly bool) (*Document, error) {
	doc, err := NewDocument(DocumentOptions{ID: state.ID, RootID: state.RootID, HistoryID: state.HistoryID, SourceID: state.SourceID, Mode: state.Mode, Format: state.Format, Recovery: state.Recovery, ReadOnly: readOnly})
	if err != nil {
		return nil, err
	}
	if state.Revision == 0 || state.SaveRevision == 0 || state.SaveRevision > state.Revision || savedRoot == 0 || savedFormat.Validate() != nil || state.Dirty != (state.RootID != savedRoot || state.Format != savedFormat) {
		return nil, ErrInvalid
	}
	doc.state = state
	doc.savedRoot = savedRoot
	doc.savedFormat = savedFormat
	return doc, nil
}

// ObserveSource публикует новое наблюдаемое поколение SourceRoot без правки.
// expected — текущая ревизия, next — новый ненулевой immutable root ID.
// Возвращает ошибку stale/mode/overflow; разрешён только Browse без history/WAL.
// Dirty остаётся false, save revision и saved root следуют внешнему источнику.
func (doc *Document) ObserveSource(expected Revision, next RootID) error {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	if doc.state.Revision != expected {
		return ErrStale
	}
	if doc.state.Mode != Browse || doc.state.HistoryID != 0 || doc.state.Dirty || doc.reservation != nil || doc.commitUncertain {
		return ErrReadOnly
	}
	if next == 0 || next == doc.state.RootID {
		return ErrInvalid
	}
	revision, err := expected.Next()
	if err != nil {
		return err
	}
	doc.state.RootID, doc.state.Revision, doc.state.SaveRevision = next, revision, revision
	doc.savedRoot, doc.savedFormat = next, doc.state.Format
	return nil
}
