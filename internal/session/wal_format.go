package session

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// WALMaxFrameBytes ограничивает один кадр WAL одним МиБ; число кадров
// и общий размер транзакции этим значением не ограничиваются.
const WALMaxFrameBytes = 1 << 20

// walHeaderBytes — фиксированная длина заголовка UEWL schema 1 в байтах.
const walHeaderBytes = 128

// walFrameHeaderBytes — длина заголовка UEWF без payload в байтах.
const walFrameHeaderBytes = 32

// walBegin начинает транзакцию с ожидаемыми before/after refs.
const walBegin = 1

// walStore добавляет одну ссылку sealed raw store текущей транзакции.
const walStore = 2

// walCommit завершает транзакцию количеством stores и hash всех её предыдущих кадров.
const walCommit = 3

var (
	// ErrWALCorrupt — повреждён WAL; доступен только подтверждённый префикс.
	ErrWALCorrupt = errors.New("повреждён WAL; доступен только подтверждённый префикс")
	// ErrWALTruncated — последняя транзакция WAL оборвана.
	ErrWALTruncated = errors.New("последняя транзакция WAL оборвана")
	// ErrWALSchema — неподдерживаемая схема WAL; запись запрещена.
	ErrWALSchema = errors.New("неподдерживаемая схема WAL; запись запрещена")
	// ErrWALFailed — WAL требует обследования после ошибки записи.
	ErrWALFailed = errors.New("WAL требует обследования после ошибки записи")
	// walCRC задаёт CRC32C Castagnoli для выявления повреждения кадров.
	walCRC = crc32.MakeTable(crc32.Castagnoli)
)

// WALBase связывает DocumentID и физическую Generation с исходными
// Sequence/Revision и защищёнными ссылками Root/History checkpoint.
type WALBase struct {
	DocumentID           document.DocumentID
	Generation, Sequence uint64
	Revision             document.Revision
	Root, History        document.PageRef
}

// WALRecord описывает логическую транзакцию: Sequence/Revision возрастают,
// BeforeRoot/AfterRoot и History связывают состояния, Group объединяет Undo,
// HistoryCursor фиксирует положение в общей истории.
type WALRecord struct {
	Sequence                       uint64
	Revision                       document.Revision
	BeforeRoot, AfterRoot, History document.PageRef
	Group, HistoryCursor           uint64
}

// WALStore ссылается на уже синхронизированный immutable descriptor. Проверка
// hash/identity самого store производится при replay его disk catalogue.
type WALStore struct {
	ID, Generation uint64
	Kind           document.PieceKind
	Seal           document.PageRef
}

// WALClock поставляет Now() для оценки возраста незащищённых изменений.
// Возвращаемое время должно иметь согласованную шкалу в пределах одного WAL.
type WALClock interface{ Now() time.Time }

// wallClock использует системное время с монотонной компонентой Go.
type wallClock struct{}

// Now возвращает текущее время time.Now для оценки задержки защиты.
func (wallClock) Now() time.Time { return time.Now() }

// WALStatus содержит CommittedSequence принятых и DurableSequence
// синхронизированных транзакций, CommittedBytes подтверждённого префикса,
// PendingSince начала отставания, Failed запрета записи и CommitUncertain
// неопределённого результата последнего Commit.
type WALStatus struct {
	CommittedSequence, DurableSequence, CommittedBytes uint64
	PendingSince                                       time.Time
	Failed                                             bool
	CommitUncertain                                    bool
}

// validRef проверяет ненулевые ID и SHA-256 ссылки страницы.
func validRef(ref document.PageRef) bool { return ref.ID != 0 && ref.Checksum != ([sha256.Size]byte{}) }

// putRef записывает ID и SHA-256 в фиксированное 40-байтовое поле.
func putRef(data []byte, ref document.PageRef) {
	binary.LittleEndian.PutUint64(data[:8], ref.ID)
	copy(data[8:40], ref.Checksum[:])
}

// getRef декодирует 40-байтовую ссылку без семантической проверки.
func getRef(data []byte) document.PageRef {
	ref := document.PageRef{ID: binary.LittleEndian.Uint64(data[:8])}
	copy(ref.Checksum[:], data[8:40])
	return ref
}

// allZero проверяет канонические нулевые reserved поля схемы.
func allZero(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}
	return true
}

// validate проверяет идентичности, версии и ссылки checkpoint базы.
func (b WALBase) validate() bool {
	return b.DocumentID != 0 && b.Generation != 0 && b.Sequence != 0 && b.Revision != 0 && validRef(b.Root) && validRef(b.History)
}

// validate проверяет ненулевые версии и ссылки логической записи.
func (r WALRecord) validate() bool {
	return r.Sequence != 0 && r.Revision != 0 && validRef(r.BeforeRoot) && validRef(r.AfterRoot) && validRef(r.History)
}

// validate допускает только ненулевой sealed base/add store.
func (s WALStore) validate() bool {
	return s.ID != 0 && s.Generation != 0 && (s.Kind == document.BasePiece || s.Kind == document.AddPiece) && validRef(s.Seal)
}

// encodeWALHeader кодирует checkpoint базы и CRC32C заголовка UEWL.
func encodeWALHeader(base WALBase) [walHeaderBytes]byte {
	var out [walHeaderBytes]byte
	copy(out[:4], "UEWL")
	binary.LittleEndian.PutUint16(out[4:6], 1)
	binary.LittleEndian.PutUint64(out[8:16], uint64(base.DocumentID))
	binary.LittleEndian.PutUint64(out[16:24], base.Generation)
	binary.LittleEndian.PutUint64(out[24:32], base.Sequence)
	binary.LittleEndian.PutUint64(out[32:40], uint64(base.Revision))
	putRef(out[40:80], base.Root)
	putRef(out[80:120], base.History)
	binary.LittleEndian.PutUint32(out[120:124], crc32.Checksum(out[:120], walCRC))
	return out
}

// decodeWALHeader проверяет схему, CRC, reserved поля и идентичности checkpoint.
func decodeWALHeader(data []byte) (WALBase, error) {
	if len(data) != walHeaderBytes || string(data[:4]) != "UEWL" {
		return WALBase{}, ErrWALCorrupt
	}
	if binary.LittleEndian.Uint16(data[4:6]) != 1 || binary.LittleEndian.Uint16(data[6:8]) != 0 {
		return WALBase{}, ErrWALSchema
	}
	if !allZero(data[124:]) || binary.LittleEndian.Uint32(data[120:124]) != crc32.Checksum(data[:120], walCRC) {
		return WALBase{}, ErrWALCorrupt
	}
	base := WALBase{DocumentID: document.DocumentID(binary.LittleEndian.Uint64(data[8:16])), Generation: binary.LittleEndian.Uint64(data[16:24]), Sequence: binary.LittleEndian.Uint64(data[24:32]), Revision: document.Revision(binary.LittleEndian.Uint64(data[32:40])), Root: getRef(data[40:80]), History: getRef(data[80:120])}
	if !base.validate() {
		return WALBase{}, ErrWALCorrupt
	}
	return base, nil
}

// encodeWALRecord кодирует тело Begin; sequence передаётся в заголовке кадра.
func encodeWALRecord(record WALRecord) [144]byte {
	var out [144]byte
	binary.LittleEndian.PutUint64(out[:8], uint64(record.Revision))
	binary.LittleEndian.PutUint64(out[8:16], record.Group)
	binary.LittleEndian.PutUint64(out[16:24], record.HistoryCursor)
	putRef(out[24:64], record.BeforeRoot)
	putRef(out[64:104], record.AfterRoot)
	putRef(out[104:144], record.History)
	return out
}

// decodeWALRecord связывает проверенное тело Begin с sequence кадра.
func decodeWALRecord(data []byte, sequence uint64) (WALRecord, error) {
	if len(data) != 144 {
		return WALRecord{}, ErrWALCorrupt
	}
	r := WALRecord{Sequence: sequence, Revision: document.Revision(binary.LittleEndian.Uint64(data[:8])), Group: binary.LittleEndian.Uint64(data[8:16]), HistoryCursor: binary.LittleEndian.Uint64(data[16:24]), BeforeRoot: getRef(data[24:64]), AfterRoot: getRef(data[64:104]), History: getRef(data[104:144])}
	if !r.validate() {
		return WALRecord{}, ErrWALCorrupt
	}
	return r, nil
}

// encodeWALStore кодирует фиксированную ссылку sealed store.
func encodeWALStore(store WALStore) [64]byte {
	var out [64]byte
	binary.LittleEndian.PutUint64(out[:8], store.ID)
	binary.LittleEndian.PutUint64(out[8:16], store.Generation)
	out[16] = byte(store.Kind)
	putRef(out[24:64], store.Seal)
	return out
}

// decodeWALStore проверяет длину, reserved поля, вид и ссылку store.
func decodeWALStore(data []byte) (WALStore, error) {
	if len(data) != 64 || !allZero(data[17:24]) {
		return WALStore{}, ErrWALCorrupt
	}
	s := WALStore{ID: binary.LittleEndian.Uint64(data[:8]), Generation: binary.LittleEndian.Uint64(data[8:16]), Kind: document.PieceKind(data[16]), Seal: getRef(data[24:64])}
	if !s.validate() {
		return WALStore{}, ErrWALCorrupt
	}
	return s, nil
}

// makeWALFrame обрамляет ограниченное тело magic/schema/kind/sequence и CRC32C.
func makeWALFrame(kind byte, sequence uint64, body []byte) []byte {
	frame := make([]byte, walFrameHeaderBytes+len(body))
	copy(frame[:4], "UEWF")
	binary.LittleEndian.PutUint16(frame[4:6], 1)
	frame[8] = kind
	binary.LittleEndian.PutUint32(frame[12:16], uint32(len(body)))
	binary.LittleEndian.PutUint64(frame[16:24], sequence)
	copy(frame[32:], body)
	crc := crc32.Update(0, walCRC, frame[:24])
	crc = crc32.Update(crc, walCRC, frame[28:])
	binary.LittleEndian.PutUint32(frame[24:28], crc)
	return frame
}
