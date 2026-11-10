package result

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// rowCoreBytes/rowSourceBytes задают проверяемую URB1 запись schema-1 metadata.
// Старые JSON записи читаются прежним strict decoder, новые не повторяют имена
// полей и десятичные массивы SHA для каждого результата.
const rowCoreBytes, rowSourceBytes = 216, 88

// appendRowFrame добавляет numeric row и CRC в caller-owned bounded batch.
// row предварительно проверена validateRow; ни текст, ни platform path не входят.
func appendRowFrame(dst []byte, row ResultRow) []byte {
	size := rowCoreBytes
	if row.Version.Source != nil {
		size += rowSourceBytes
	}
	start := len(dst)
	dst = append(dst, make([]byte, size+8)...)
	frame := dst[start:]
	binary.LittleEndian.PutUint32(frame[:4], uint32(size))
	data := frame[8:]
	copy(data, "URB1")
	offset := 8
	put := func(value uint64) { binary.LittleEndian.PutUint64(data[offset:], value); offset += 8 }
	position := func(p document.DocPosition) { put(uint64(p.RootID)); put(uint64(p.PieceID)); put(p.Offset) }
	ref := func(p PayloadRef) { put(p.Offset); put(p.Length); copy(data[offset:], p.SHA256[:]); offset += 32 }
	put(row.SourceID)
	put(row.SourceLine)
	put(uint64(row.Version.DocumentID))
	put(uint64(row.Version.RootID))
	put(uint64(row.Version.Revision))
	position(row.Range.Start)
	position(row.Range.End)
	ref(row.PayloadRef)
	ref(row.MatchRangesRef.Payload)
	put(row.MatchRangesRef.Count)
	put(uint64(row.MatchRangesRef.Revision))
	put(uint64(row.MatchRangesRef.RootID))
	if v := row.Version.Source; v != nil {
		data[4] = 1
		if v.HasFullHash {
			data[4] |= 2
		}
		switch v.Identity.System {
		case "Linux":
			data[5] = 1
		case "Windows":
			data[5] = 2
		case "Darwin":
			data[5] = 3
		}
		put(v.Generation)
		put(v.Identity.VolumeID)
		put(v.Identity.FileHigh)
		put(v.Identity.FileLow)
		put(v.Size)
		put(uint64(v.Modified.Seconds))
		binary.LittleEndian.PutUint32(data[offset:], v.Modified.Nanoseconds)
		offset += 8
		copy(data[offset:], v.FullHash[:])
	}
	binary.LittleEndian.PutUint32(frame[4:8], crc32.Checksum(data, resultCRC))
	return dst
}

// decodeRow читает полностью одну URB1/legacy JSON запись; неизвестные flags,
// reserved bytes, длины и trailing JSON отклоняются до проверки ссылок caller.
func decodeRow(data []byte) (ResultRow, error) {
	var row ResultRow
	if len(data) > 0 && data[0] == '{' {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&row); err != nil {
			return row, ErrCorrupt
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			return row, ErrCorrupt
		}
		return row, nil
	}
	if len(data) != rowCoreBytes && len(data) != rowCoreBytes+rowSourceBytes || string(data[:4]) != "URB1" || data[4] > 3 || data[4] == 2 || data[6] != 0 || data[7] != 0 {
		return row, ErrCorrupt
	}
	hasSource := data[4]&1 != 0
	if hasSource != (len(data) == rowCoreBytes+rowSourceBytes) || !hasSource && data[5] != 0 || hasSource && (data[5] < 1 || data[5] > 3) {
		return row, ErrCorrupt
	}
	offset := 8
	get := func() uint64 { value := binary.LittleEndian.Uint64(data[offset:]); offset += 8; return value }
	position := func() document.DocPosition {
		return document.DocPosition{RootID: document.RootID(get()), PieceID: document.PieceID(get()), Offset: get()}
	}
	ref := func() PayloadRef {
		p := PayloadRef{Offset: get(), Length: get()}
		copy(p.SHA256[:], data[offset:offset+32])
		offset += 32
		return p
	}
	row.SourceID, row.SourceLine = get(), get()
	row.Version.DocumentID = document.DocumentID(get())
	row.Version.RootID = document.RootID(get())
	row.Version.Revision = document.Revision(get())
	row.Range = document.DocRange{Start: position(), End: position()}
	row.PayloadRef = ref()
	row.MatchRangesRef.Payload = ref()
	row.MatchRangesRef.Count = get()
	row.MatchRangesRef.Revision = document.Revision(get())
	row.MatchRangesRef.RootID = document.RootID(get())
	if hasSource {
		v := &source.SourceVersion{HasFullHash: data[4]&2 != 0}
		v.Identity.System = []string{"", "Linux", "Windows", "Darwin"}[data[5]]
		v.Generation = get()
		v.Identity.VolumeID = get()
		v.Identity.FileHigh = get()
		v.Identity.FileLow = get()
		v.Size = get()
		v.Modified.Seconds = int64(get())
		v.Modified.Nanoseconds = binary.LittleEndian.Uint32(data[offset:])
		offset += 4
		if binary.LittleEndian.Uint32(data[offset:]) != 0 {
			return row, ErrCorrupt
		}
		offset += 4
		copy(v.FullHash[:], data[offset:offset+32])
		row.Version.Source = v
	}
	return row, nil
}
