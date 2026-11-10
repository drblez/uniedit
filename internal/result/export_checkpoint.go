package result

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

var (
	// ErrExportRecovery запрещает дописывание/удаление после подмены или неизвестной публикации.
	ErrExportRecovery = errors.New("экспорт требует обследования перед продолжением")
	// ErrExportSchema сохраняет неизвестный manifest без попытки обновления.
	ErrExportSchema = errors.New("неподдерживаемая схема checkpoint экспорта")
)

// ExportSelection закрепляет полный набор либо дисковый список выбранных row IDs.
// Сами ID не материализуются в manifest; backend проверяет их hash и порядок.
type ExportSelection struct {
	// All выбирает весь фиксированный префикс; ID/Generation тогда равны 0.
	All bool
	// ID/Generation адресуют immutable дисковый выбор, Rows — число выбранных строк.
	ID, Generation, Rows uint64
	// SHA256 защищает порядок выбора; для All вычисляется AllSelectionHash.
	SHA256 [32]byte
}

// AllSelectionHash возвращает стабильный hash выбора всех rows подтверждённого
// префикса, без построения массива ID. rows — uint64 число строк с нуля.
func AllSelectionHash(rows uint64) [32]byte {
	var data [16]byte
	copy(data[:8], "all-rows")
	binary.LittleEndian.PutUint64(data[8:], rows)
	return sha256.Sum256(data[:])
}

// ExportPlan неизменяем после создания temp. Исходный документ не участвует в
// повторе: весь текст берётся из закреплённого result store.
type ExportPlan struct {
	// ExportID ненулевой и не переиспользуется для другого назначения/выбора.
	ExportID uint64
	// Store/Boundary закрепляют поколение, полную подтверждённую границу и счётчики.
	Store    Identity
	Boundary Boundary
	// SourceLedger закрепляет имена источников для file-text-v1; text-v1 оставляет ноль.
	SourceLedger LedgerBoundary `json:",omitempty"`
	// Completeness сохраняет исходную пометку неполноты и не меняется после экспорта.
	Completeness Completeness
	// Selection закрепляет набор ID и порядок без RAM массива всех выбранных строк.
	Selection ExportSelection
	// Format/Encoding: text-v1 сохраняет sourceID; file-text-v1 — JSON имя источника.
	// Далее :sourceLine, TAB, байты проекции строки без изменений (включая
	// недопустимые в UTF-8), LF. Encoding плана — UTF-8.
	Format   string
	Encoding document.Encoding
	// Destination — абсолютный путь, доступный UI/worker, не диагностическим логам.
	Destination string
}

// valid проверяет неизменяемый план и поддержанную схему формата до файловых вызовов.
func (p ExportPlan) valid() bool {
	if p.ExportID == 0 || !p.Store.valid() || (p.Format != "text-v1" && p.Format != "file-text-v1") || p.Encoding != document.UTF8 || !filepath.IsAbs(p.Destination) || !utf8.ValidString(p.Destination) || strings.ContainsRune(p.Destination, 0) || p.Boundary.IndexBytes < headerBytes || p.Boundary.MetadataBytes < headerBytes || p.Boundary.PayloadBytes < headerBytes || p.Selection.Rows > p.Boundary.Rows {
		return false
	}
	if p.Format == "file-text-v1" {
		if p.SourceLedger.Bytes < headerBytes || p.SourceLedger.Bytes > math.MaxInt64 || p.SourceLedger.Sources > (math.MaxInt64-headerBytes)/32 || p.SourceLedger.IndexBytes != headerBytes+p.SourceLedger.Sources*32 {
			return false
		}
	} else if p.SourceLedger != (LedgerBoundary{}) {
		return false
	}
	switch p.Completeness {
	case Queued, Running, Completed, Cancelled, Incomplete, Failed:
	default:
		return false
	}
	if p.Selection.All {
		return p.Selection.ID == 0 && p.Selection.Generation == 0 && p.Selection.Rows == p.Boundary.Rows && p.Selection.SHA256 == AllSelectionHash(p.Boundary.Rows)
	}
	return p.Selection.ID != 0 && p.Selection.Generation != 0 && p.Selection.SHA256 != [32]byte{}
}

// ExportCursor адресует следующий output byte без повторения заголовка/номера/текста.
type ExportCursor struct {
	// Row — ordinal выбора, не ID исходной строки результата.
	Row uint64
	// Phase — Header/Prefix/Payload/Newline/Done; Offset — bytes внутри этой части.
	Phase  string
	Offset uint64
}

// ExportObjects содержит проверенную identity каталога и собственного temp.
type ExportObjects struct {
	// Directory/Temp — стабильные filesystem identities, не size/mtime.
	Directory, Temp source.FileIdentity
	// TransactionDirectory — private каталог temp; ноль допускается старым backend.
	TransactionDirectory source.FileIdentity
	// TempBytes — текущая длина; Quiescent подтверждает отсутствие неизвестного I/O владельца.
	TempBytes uint64
	Quiescent bool
}

// ExportCheckpoint схемы 1 удерживает план, temp и полный устойчивый output prefix.
// UTF-8 encoder не имеет переносимого состояния между полными символами.
type ExportCheckpoint struct {
	// Schema равна 1; Plan включает поколение/границу/выбор/формат/кодирование/назначение.
	Schema uint32
	Plan   ExportPlan
	// Directory/Temp закрепляют identities, проверяемые до truncate/продолжения.
	Directory, Temp source.FileIdentity
	// TransactionDirectory защищает возобновление от подмены private каталога temp.
	TransactionDirectory source.FileIdentity `json:",omitempty"`
	// ConfirmedOutputBytes/PrefixSHA256 подтверждаются только после Sync temp.
	ConfirmedOutputBytes uint64
	PrefixSHA256         [32]byte
	// Cursor указывает следующую часть/строку/byte. Stage также сохраняет явное
	// решение Discarding/Discarded до cleanup, чтобы сбой не возрождал экспорт.
	Cursor ExportCursor
	Stage  string
}

// valid проверяет schema и bounded координаты; принадлежность файлов проверяет ExportIO.
func (c ExportCheckpoint) valid() error {
	if c.Schema != 1 {
		return ErrExportSchema
	}
	if !c.Plan.valid() || c.Directory.Validate() != nil || c.Temp.Validate() != nil || c.PrefixSHA256 == [32]byte{} || c.ConfirmedOutputBytes > math.MaxInt64 || c.Cursor.Row > c.Plan.Selection.Rows {
		return ErrExportRecovery
	}
	if c.TransactionDirectory != (source.FileIdentity{}) && c.TransactionDirectory.Validate() != nil {
		return ErrExportRecovery
	}
	switch c.Cursor.Phase {
	case "Header", "Prefix", "Payload", "Newline":
	case "Done":
		if c.Cursor.Row != c.Plan.Selection.Rows || c.Cursor.Offset != 0 {
			return ErrExportRecovery
		}
	default:
		return ErrExportRecovery
	}
	switch c.Stage {
	case "Prepared", "Discarding", "Discarded":
	case "Publishing", "Published":
		if c.Cursor.Phase != "Done" {
			return ErrExportRecovery
		}
	default:
		return ErrExportRecovery
	}
	return nil
}

// EncodeExportCheckpoint сериализует c в UEX1 кадр ≤256 КиБ с SHA-256.
// Возвращает собственные bytes либо ошибку схемы/координат; caller публикует их
// атомарно после Sync temp и затем Sync каталога, сохраняя прежнюю точку при сбое.
func EncodeExportCheckpoint(c ExportCheckpoint) ([]byte, error) {
	if err := c.valid(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(c)
	if err != nil || len(body) > (256<<10)-40 {
		return nil, ErrExportRecovery
	}
	data := make([]byte, 40, len(body)+40)
	copy(data[:4], "UEX1")
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(body)))
	digest := sha256.Sum256(body)
	copy(data[8:40], digest[:])
	return append(data, body...), nil
}

// DecodeExportCheckpoint проверяет data до разбора, сохраняя вход неизменным.
// Возвращает checkpoint либо ошибку schema/hash/координат; неизвестный manifest
// не перезаписывается и не разрешает автоматическое удаление temp.
func DecodeExportCheckpoint(data []byte) (ExportCheckpoint, error) {
	if len(data) < 40 || len(data) > 256<<10 || string(data[:4]) != "UEX1" || uint64(binary.LittleEndian.Uint32(data[4:8])) != uint64(len(data)-40) {
		return ExportCheckpoint{}, ErrExportRecovery
	}
	if !utf8.Valid(data[40:]) {
		return ExportCheckpoint{}, ErrExportRecovery
	}
	digest := sha256.Sum256(data[40:])
	if !bytes.Equal(data[8:40], digest[:]) {
		return ExportCheckpoint{}, ErrExportRecovery
	}
	var c ExportCheckpoint
	decoder := json.NewDecoder(bytes.NewReader(data[40:]))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return ExportCheckpoint{}, ErrExportRecovery
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return ExportCheckpoint{}, ErrExportRecovery
	}
	if err := c.valid(); err != nil {
		return ExportCheckpoint{}, err
	}
	return c, nil
}

// ExportIO — файловая capability одного изолированного worker и одного ExportID.
// Все методы получают ctx, выполняют controlled I/O, возвращают ошибку без логов
// с путями/текстом; неизвестный исход удерживает свои файлы и pin до обследования.
type ExportIO interface {
	// Pin закрепляет поколение/выбор plan; повтор для того же ExportID идемпотентен.
	Pin(ctx context.Context, plan ExportPlan) error
	// VerifyPins проверяет закреплённые metadata/payload/selection, включая SHA/порядок.
	VerifyPins(ctx context.Context, plan ExportPlan) error
	// Objects обследует temp без ссылок и его каталог; Quiescent=false запрещает запись.
	Objects(ctx context.Context) (ExportObjects, error)
	// ReadAt/WriteAt заимствуют data только до возврата и ограничивают порцию 256 КиБ.
	ReadAt(ctx context.Context, data []byte, offset int64) (int, error)
	WriteAt(ctx context.Context, data []byte, offset int64) (int, error)
	// Truncate меняет только проверенный собственный temp после подтверждённого выхода I/O.
	Truncate(ctx context.Context, length uint64) error
	// Sync закрепляет temp; CloseTemp подтверждает закрытие перед публикацией.
	Sync(ctx context.Context) error
	CloseTemp(ctx context.Context) error
	// SaveCheckpoint атомарно публикует data и Sync каталога, удерживая старый manifest
	// до установленного исхода. LoadCheckpoint возвращает собственные manifest bytes.
	SaveCheckpoint(ctx context.Context, data []byte) error
	LoadCheckpoint(ctx context.Context) ([]byte, error)
	// SelectedRow переводит ordinal дискового выбора selection в store row ID.
	SelectedRow(ctx context.Context, selection ExportSelection, ordinal uint64) (uint64, error)
	// Publish выполняет no-clobber один раз; ошибка сохраняет Publishing для обследования.
	Publish(ctx context.Context, checkpoint ExportCheckpoint) error
	// Published проверяет identity/полный hash назначения после неопределённого Publish.
	// false,nil разрешён только при доказанном отсутствии назначения и проверенном
	// полном собственном temp; конфликт/неопределённость возвращает ошибку.
	Published(ctx context.Context, checkpoint ExportCheckpoint) (bool, error)
	// SyncPublished подтверждает долговечность назначения и каталога.
	SyncPublished(ctx context.Context) error
	// ReleasePins идемпотентно освобождает только ссылки этого ExportID после Published/Discard.
	ReleasePins(ctx context.Context, plan ExportPlan) error
	// DiscardOwn удаляет только проверенные собственные partial файлы после quiescence.
	DiscardOwn(ctx context.Context, checkpoint ExportCheckpoint) error
}

// ExportSourceNamer предоставляет immutable имя из SourceLedger закреплённого
// ExportPlan, не из актуального документа/файла. Нужен только file-text-v1.
type ExportSourceNamer interface {
	// SourceName получает ctx и ненулевой source ID; возвращает owned UTF-8 имя
	// без NUL либо ошибку версии/чтения. Результат неизменен при каждом resume.
	SourceName(ctx context.Context, sourceID uint64) (string, error)
}
