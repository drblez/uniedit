package result

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"math"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// EncodeExportPlan создаёт immutable UEXP definition до появления output temp.
// plan содержит только подтверждённый store/выбор/destination. Возвращает owned
// bytes≤256 КиБ либо ошибку параметров; caller пишет/Sync их в private ExportObject.
func EncodeExportPlan(plan ExportPlan) ([]byte, error) {
	if !plan.valid() {
		return nil, ErrInvalid
	}
	body, err := json.Marshal(plan)
	if err != nil || len(body) > (256<<10)-40 {
		return nil, ErrExportRecovery
	}
	data := make([]byte, 40, 40+len(body))
	copy(data, "UEXP")
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(body)))
	digest := sha256.Sum256(body)
	copy(data[8:40], digest[:])
	return append(data, body...), nil
}

// DecodeExportPlan проверяет UEXP schema/hash и все поля до выдачи definition.
// data заимствованы и не изменяются; результат владеет строками. Неизвестная схема
// возвращает ErrExportSchema и не разрешает перезапись/удаление metadata/temp.
func DecodeExportPlan(data []byte) (ExportPlan, error) {
	if len(data) < 40 || len(data) > 256<<10 {
		return ExportPlan{}, ErrExportRecovery
	}
	if string(data[:4]) != "UEXP" {
		return ExportPlan{}, ErrExportSchema
	}
	if uint64(binary.LittleEndian.Uint32(data[4:8])) != uint64(len(data)-40) {
		return ExportPlan{}, ErrExportRecovery
	}
	if !utf8.Valid(data[40:]) {
		return ExportPlan{}, ErrExportRecovery
	}
	digest := sha256.Sum256(data[40:])
	if !bytes.Equal(data[8:40], digest[:]) {
		return ExportPlan{}, ErrExportRecovery
	}
	var plan ExportPlan
	decoder := json.NewDecoder(bytes.NewReader(data[40:]))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return ExportPlan{}, ErrExportRecovery
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF || !plan.valid() {
		return ExportPlan{}, ErrExportRecovery
	}
	return plan, nil
}

// selectionHeader закрепляет identities, hash и количество без массива IDs.
func selectionHeader(selection ExportSelection, store Identity) [128]byte {
	var data [128]byte
	copy(data[:4], "UES1")
	binary.LittleEndian.PutUint16(data[4:6], 1)
	for index, value := range []uint64{selection.ID, store.SetID, store.Generation} {
		binary.LittleEndian.PutUint64(data[8+index*8:], value)
	}
	copy(data[32:64], store.QuerySHA256[:])
	binary.LittleEndian.PutUint64(data[64:72], selection.Rows)
	copy(data[72:104], selection.SHA256[:])
	binary.LittleEndian.PutUint64(data[104:112], selection.Generation)
	binary.LittleEndian.PutUint32(data[124:], crc32.Checksum(data[:124], resultCRC))
	return data
}

// selectionRecordCRC связывает row ID с его ordinal и полным namespace выбора.
func selectionRecordCRC(selection ExportSelection, store Identity, ordinal, row uint64) uint32 {
	var data [80]byte
	copy(data[:32], store.QuerySHA256[:])
	for index, value := range []uint64{selection.ID, selection.Generation, store.SetID, store.Generation, ordinal, row} {
		binary.LittleEndian.PutUint64(data[32+index*8:], value)
	}
	return crc32.Checksum(data[:], resultCRC)
}

// CreateExportSelection пишет stream возрастающих row IDs в новый private file.
// ctx задаёт отмену; id/generation ненулевые, store — точная identity, availableRows
// — граница frozen набора. stream синхронно вызывает emit без заимствования после
// возврата. Возвращает hash/count reference либо ошибку порядка/диапазона/I/O.
// Память≤64 КиБ; Data Sync предшествует header/Sync, caller затем Sync каталога.
func CreateExportSelection(ctx context.Context, file document.PageBackend, id, generation uint64, store Identity, availableRows uint64, stream func(func(uint64) error) error) (ExportSelection, error) {
	if ctx == nil || file == nil || id == 0 || generation == 0 || !store.valid() || stream == nil {
		return ExportSelection{}, ErrInvalid
	}
	size, err := file.Size(ctx)
	if err != nil {
		return ExportSelection{}, err
	}
	if size != 0 {
		return ExportSelection{}, ErrInvalid
	}
	selection := ExportSelection{ID: id, Generation: generation}
	hash := sha256.New()
	buffer := make([]byte, 0, 64<<10)
	offset := uint64(128)
	var previous uint64
	flush := func() error {
		if len(buffer) == 0 {
			return nil
		}
		if err := writeExact(ctx, file, buffer, offset); err != nil {
			return err
		}
		offset += uint64(len(buffer))
		buffer = buffer[:0]
		return nil
	}
	err = stream(func(row uint64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if row >= availableRows || selection.Rows > 0 && row <= previous || selection.Rows >= (math.MaxInt64-128)/16 {
			return ErrInvalid
		}
		var record [16]byte
		binary.LittleEndian.PutUint64(record[:8], row)
		binary.LittleEndian.PutUint32(record[8:12], selectionRecordCRC(selection, store, selection.Rows, row))
		_, _ = hash.Write(record[:8])
		buffer = append(buffer, record[:]...)
		selection.Rows++
		previous = row
		if len(buffer) == cap(buffer) {
			return flush()
		}
		return nil
	})
	if err != nil {
		return ExportSelection{}, err
	}
	if err = flush(); err != nil {
		return ExportSelection{}, err
	}
	if err = file.Sync(ctx); err != nil {
		return ExportSelection{}, err
	}
	copy(selection.SHA256[:], hash.Sum(nil))
	header := selectionHeader(selection, store)
	if err = writeExact(ctx, file, header[:], 0); err != nil {
		return ExportSelection{}, err
	}
	if err = file.Sync(ctx); err != nil {
		return ExportSelection{}, err
	}
	return selection, nil
}

// ExportSelectionReader заимствует immutable file после полной проверки hash/порядка.
// Один Row читает 16 bytes по прямому offset; содержимое документа не используется.
type ExportSelectionReader struct {
	file          document.PageBackend
	selection     ExportSelection
	store         Identity
	availableRows uint64
}

// OpenExportSelection проверяет selection/полный file hash/CRC/порядок за O(rows).
// ctx управляет проверкой; store и availableRows относятся к frozen границе.
// Возвращает reader либо ошибку schema/подмены/I/O, файл остаётся у вызывающего.
func OpenExportSelection(ctx context.Context, file document.PageBackend, selection ExportSelection, store Identity, availableRows uint64) (*ExportSelectionReader, error) {
	if ctx == nil || file == nil || selection.All || selection.ID == 0 || selection.Generation == 0 || selection.SHA256 == [32]byte{} || !store.valid() || selection.Rows > availableRows || selection.Rows > (math.MaxInt64-128)/16 {
		return nil, ErrInvalid
	}
	size, err := file.Size(ctx)
	if err != nil {
		return nil, err
	}
	if size != 128+selection.Rows*16 {
		return nil, ErrExportRecovery
	}
	var actual [128]byte
	if err = readExportJournalExact(ctx, file, actual[:], 0); err != nil {
		return nil, err
	}
	if string(actual[:4]) != "UES1" || binary.LittleEndian.Uint16(actual[4:6]) != 1 {
		return nil, ErrExportSchema
	}
	if actual != selectionHeader(selection, store) {
		return nil, ErrExportRecovery
	}
	reader := &ExportSelectionReader{file: file, selection: selection, store: store, availableRows: availableRows}
	buffer := make([]byte, 64<<10)
	hash := sha256.New()
	var previous uint64
	for first := uint64(0); first < selection.Rows; {
		count := min(uint64(len(buffer)/16), selection.Rows-first)
		if err = readExportJournalExact(ctx, file, buffer[:count*16], 128+first*16); err != nil {
			return nil, err
		}
		for index := uint64(0); index < count; index++ {
			record := buffer[index*16 : (index+1)*16]
			row, err := reader.decode(record, first+index)
			if err != nil {
				return nil, err
			}
			if first+index > 0 && row <= previous {
				return nil, ErrExportRecovery
			}
			_, _ = hash.Write(record[:8])
			previous = row
		}
		first += count
	}
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	if digest != selection.SHA256 {
		return nil, ErrExportRecovery
	}
	return reader, nil
}

// decode проверяет один fixed-width ID вместе с его ordinal/namespace.
func (r *ExportSelectionReader) decode(data []byte, ordinal uint64) (uint64, error) {
	if len(data) != 16 {
		return 0, ErrExportRecovery
	}
	row := binary.LittleEndian.Uint64(data[:8])
	if row >= r.availableRows || binary.LittleEndian.Uint32(data[12:16]) != 0 || binary.LittleEndian.Uint32(data[8:12]) != selectionRecordCRC(r.selection, r.store, ordinal, row) {
		return 0, ErrExportRecovery
	}
	return row, nil
}

// Row возвращает store row ID по нулевому ordinal выбора за O(1), без префиксного
// чтения. ctx ограничивает I/O; выход за selection.Rows/CRC/подмена дают ошибку.
func (r *ExportSelectionReader) Row(ctx context.Context, ordinal uint64) (uint64, error) {
	if r == nil || ctx == nil || ordinal >= r.selection.Rows {
		return 0, ErrInvalid
	}
	var record [16]byte
	if err := readExportJournalExact(ctx, r.file, record[:], 128+ordinal*16); err != nil {
		return 0, err
	}
	return r.decode(record[:], ordinal)
}
