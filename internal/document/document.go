package document

import "sync"

type Mode string

const (
	Browse       Mode = "Browse"
	EditFull     Mode = "EditFull"
	EditWindowed Mode = "EditWindowed"
)

func (mode Mode) Valid() bool { return mode == Browse || mode == EditFull || mode == EditWindowed }

type Encoding string

const (
	UTF8    Encoding = "UTF-8"
	UTF16LE Encoding = "UTF-16LE"
	UTF16BE Encoding = "UTF-16BE"
	CP1251  Encoding = "Windows-1251"
	CP1252  Encoding = "Windows-1252"
	KOI8R   Encoding = "KOI8-R"
	CP866   Encoding = "CP866"
)

type EOL string

const (
	LF   EOL = "LF"
	CRLF EOL = "CRLF"
	CR   EOL = "CR"
)

type Format struct {
	Encoding     Encoding
	BOM          bool
	InsertionEOL EOL
}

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

type RecoveryState string

const (
	NoRecovery       RecoveryState = "None"
	PreparingBase    RecoveryState = "PreparingBase"
	Protected        RecoveryState = "Protected"
	Lagging          RecoveryState = "Lagging"
	ProtectionFailed RecoveryState = "ProtectionFailed"
)

func (state RecoveryState) Valid() bool {
	return state == NoRecovery || state == PreparingBase || state == Protected || state == Lagging || state == ProtectionFailed
}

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
	mu              sync.RWMutex
	state           DocumentSnapshot
	reservation     *publicationReservation
	commitUncertain bool
	savedRoot       RootID
	savedFormat     Format
	// readOnly — право пользовательской записи, отдельное от Full/Windowed.
	readOnly bool
}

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

func (doc *Document) Snapshot() DocumentSnapshot {
	doc.mu.RLock()
	defer doc.mu.RUnlock()
	return doc.state
}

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
func (doc *Document) MarkSaved(saved DocumentSnapshot) error {
	doc.mu.Lock()
	defer doc.mu.Unlock()
	return doc.markSavedLocked(saved)
}

// BindSavedSource фиксирует Save As вместе с savepoint. Позднее завершение Save
// прежнего пути не может объявить текущую привязку сохранённой.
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
