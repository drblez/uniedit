package session

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

const WALMaxFrameBytes = 1 << 20
const walHeaderBytes = 128
const walFrameHeaderBytes = 32
const walBegin = 1
const walStore = 2
const walCommit = 3

var (
	ErrWALCorrupt   = errors.New("повреждён WAL; доступен только подтверждённый префикс")
	ErrWALTruncated = errors.New("последняя транзакция WAL оборвана")
	ErrWALSchema    = errors.New("неподдерживаемая схема WAL; запись запрещена")
	ErrWALFailed    = errors.New("WAL требует обследования после ошибки записи")
	walCRC          = crc32.MakeTable(crc32.Castagnoli)
)

type WALBase struct {
	DocumentID           document.DocumentID
	Generation, Sequence uint64
	Revision             document.Revision
	Root, History        document.PageRef
}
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
type WALClock interface{ Now() time.Time }
type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

type WALStatus struct {
	CommittedSequence, DurableSequence, CommittedBytes uint64
	PendingSince                                       time.Time
	Failed                                             bool
	CommitUncertain                                    bool
}

func validRef(ref document.PageRef) bool { return ref.ID != 0 && ref.Checksum != ([sha256.Size]byte{}) }
func putRef(data []byte, ref document.PageRef) {
	binary.LittleEndian.PutUint64(data[:8], ref.ID)
	copy(data[8:40], ref.Checksum[:])
}
func getRef(data []byte) document.PageRef {
	ref := document.PageRef{ID: binary.LittleEndian.Uint64(data[:8])}
	copy(ref.Checksum[:], data[8:40])
	return ref
}
func allZero(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}
	return true
}
func (b WALBase) validate() bool {
	return b.DocumentID != 0 && b.Generation != 0 && b.Sequence != 0 && b.Revision != 0 && validRef(b.Root) && validRef(b.History)
}
func (r WALRecord) validate() bool {
	return r.Sequence != 0 && r.Revision != 0 && validRef(r.BeforeRoot) && validRef(r.AfterRoot) && validRef(r.History)
}
func (s WALStore) validate() bool {
	return s.ID != 0 && s.Generation != 0 && (s.Kind == document.BasePiece || s.Kind == document.AddPiece) && validRef(s.Seal)
}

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
func encodeWALStore(store WALStore) [64]byte {
	var out [64]byte
	binary.LittleEndian.PutUint64(out[:8], store.ID)
	binary.LittleEndian.PutUint64(out[8:16], store.Generation)
	out[16] = byte(store.Kind)
	putRef(out[24:64], store.Seal)
	return out
}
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
