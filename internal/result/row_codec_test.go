package result

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// TestRowCodecRoundTripAndLegacy проверяет все поля и прежние JSON записи без
// зависимости от store writer: большие координаты, signed time и platform IDs.
func TestRowCodecRoundTripAndLegacy(t *testing.T) {
	for _, system := range []string{"", "Linux", "Windows", "Darwin"} {
		for _, full := range []bool{false, true} {
			row := ResultRow{SourceID: math.MaxUint64, SourceLine: 99, Range: document.DocRange{Start: document.DocPosition{RootID: 4, PieceID: 5, Offset: math.MaxUint64}, End: document.DocPosition{RootID: 4, PieceID: 7, Offset: 8}}, PayloadRef: PayloadRef{Offset: 300, Length: 400, SHA256: [32]byte{1, 2, 3}}, MatchRangesRef: RangesRef{Payload: PayloadRef{Offset: 500, Length: 600, SHA256: [32]byte{4, 5, 6}}, Count: 7, Revision: 8, RootID: 9}}
			row.Version.DocumentID = 11
			row.Version.RootID = 12
			row.Version.Revision = 13
			if system != "" {
				row.Version.Source = &source.SourceVersion{Generation: 17, Identity: source.FileIdentity{System: system, VolumeID: 18, FileHigh: 19, FileLow: 20}, Size: 1 << 40, Modified: source.Timestamp{Seconds: -15, Nanoseconds: 999999999}, HasFullHash: full}
				if full {
					row.Version.Source.FullHash = [32]byte{3, 4, 5}
				}
			}
			frame := appendRowFrame(nil, row)
			if int(binary.LittleEndian.Uint32(frame[:4])) != len(frame)-8 {
				t.Fatal("length")
			}
			got, err := decodeRow(frame[8:])
			if err != nil || !reflect.DeepEqual(got, row) {
				t.Fatal(system, full, got, row, err)
			}
			legacy, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			got, err = decodeRow(legacy)
			if err != nil || !reflect.DeepEqual(got, row) {
				t.Fatal(got, row, err)
			}
			if _, err = decodeRow(append(legacy, []byte(" {}")...)); err == nil {
				t.Fatal("trailing JSON")
			}
			for _, offset := range []int{0, 4, 5, 6, 7} {
				bad := append([]byte(nil), frame[8:]...)
				bad[offset] = 255
				if _, err = decodeRow(bad); err == nil {
					t.Fatal("unknown header", offset)
				}
			}
			for n := range len(frame) - 8 {
				if n == rowCoreBytes && system != "" {
					continue
				}
				if _, err = decodeRow(frame[8 : 8+n]); err == nil {
					t.Fatal("truncated row", n)
				}
			}
		}
	}
}

// FuzzResultRowCodec подтверждает отказ без panic для недоверенных metadata.
func FuzzResultRowCodec(f *testing.F) {
	f.Add([]byte("URB1"))
	f.Add(appendRowFrame(nil, ResultRow{})[8:])
	f.Add([]byte("{}"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) <= MaxBatchBytes {
			_, _ = decodeRow(data)
		}
	})
}
