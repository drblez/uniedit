package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

var (
	// ErrCheckpointSchema запрещает перезаписывать неизвестную схему поиска.
	ErrCheckpointSchema = errors.New("неподдерживаемая схема checkpoint поиска")
	// ErrCheckpointCorrupt означает неполную/повреждённую контрольную границу.
	ErrCheckpointCorrupt = errors.New("повреждена контрольная точка поиска")
)

// Checkpoint закрепляет только полную строку и durable store boundary.
// Хеш запроса включает кодировку, но исключает ID запуска и изменяемый call budget.
type Checkpoint struct {
	// Schema равна 1; неизвестная схема читается только для явного отказа.
	Schema uint32
	// QuerySHA256 связывает образец, область, версии, формат и режим сравнения.
	QuerySHA256 [32]byte
	// Version — проверенная версия единственного текущего источника.
	Version SearchVersion
	// Format закрепляет кодировку/BOM и правила сохранения исходного текста.
	Format document.Format
	// ConfirmedRaw — число обработанных исходных bytes, PrefixSHA256 — их SHA-256.
	ConfirmedRaw uint64
	PrefixSHA256 [32]byte
	// StoreGeneration/CommittedStoreOffset адресуют подтверждённый CommitBatch.
	StoreGeneration, CommittedStoreOffset uint64
	// ConfirmedRows — число подтверждённых строк результата, не исходных строк.
	ConfirmedRows uint64
	// Decoder/Lines описывают следующий полный символ и исходную строку.
	Decoder source.DecoderState
	Lines   source.LineState
	// RootPosition задаёт следующий raw адрес mixed-encoding root. Нулевая позиция
	// означает обычный файловый decoder; ненулевая использует Piece decoder из root.
	RootPosition document.DocPosition
}

// QueryHash возвращает канонический SHA-256 семантики request и format либо ошибку
// Validate/формата. ID и RegexpCallBudget не входят в hash: пользователь может
// повысить бюджет и повторить неподтверждённую строку без изменения области.
func QueryHash(request SearchRequest, format document.Format) ([32]byte, error) {
	if request.Validate() != nil || format.Validate() != nil {
		return [32]byte{}, ErrInvalid
	}
	request.ID = 0
	request.RegexpCallBudget = 0
	// nil и пустой список версий каталога имеют одну семантику. Snapshot может
	// создать пустой slice; его JSON [] не должен менять hash относительно null.
	if len(request.Versions) == 0 {
		request.Versions = nil
	}
	data, err := json.Marshal(struct {
		Request SearchRequest
		Format  document.Format
	}{request, format})
	if err != nil {
		return [32]byte{}, ErrInvalid
	}
	return sha256.Sum256(data), nil
}

// valid проверяет отсутствие незавершённого символа, CR и неподтверждённого store.
func (c Checkpoint) valid() error {
	if c.Schema != 1 {
		return ErrCheckpointSchema
	}
	if c.QuerySHA256 == [32]byte{} || c.PrefixSHA256 == [32]byte{} || c.Format.Validate() != nil || c.StoreGeneration == 0 || c.CommittedStoreOffset == 0 || c.ConfirmedRaw > math.MaxInt64 {
		return ErrCheckpointCorrupt
	}
	if c.Version.Source != nil {
		if c.Version.Source.Validate() != nil || c.ConfirmedRaw > c.Version.Source.Size {
			return ErrCheckpointCorrupt
		}
	} else if c.Version.DocumentID == 0 || c.Version.RootID == 0 || c.Version.Revision == 0 {
		return ErrCheckpointCorrupt
	}
	if !c.Decoder.BOMDone || c.Decoder.Failed || c.Decoder.CarryBytes != 0 || c.Decoder.Carry != [4]byte{} || c.Lines.Line == 0 || c.Lines.PendingCR || c.Lines.LineStart != c.ConfirmedRaw || c.Lines.NextRaw != c.ConfirmedRaw {
		return ErrCheckpointCorrupt
	}
	if c.RootPosition != (document.DocPosition{}) {
		// У mixed root global stored offset и decoder offset внутри конкретного
		// base/add store различаются; resume адресует tree position, не общий codec.
		if c.Version.Source != nil || c.RootPosition.Validate() != nil || c.RootPosition.RootID != c.Version.RootID || !c.Decoder.Piece {
			return ErrCheckpointCorrupt
		}
	} else if c.Decoder.Encoding != c.Format.Encoding || c.Decoder.BOM != c.Format.BOM || c.Decoder.InputOffset != c.ConfirmedRaw {
		return ErrCheckpointCorrupt
	}
	if _, err := source.RestoreDecoder(c.Decoder); err != nil {
		return ErrCheckpointCorrupt
	}
	if _, err := source.RestoreLineCounter(c.Lines); err != nil {
		return ErrCheckpointCorrupt
	}
	return nil
}

// EncodeCheckpoint сериализует проверенный c в ограниченный кадр USC1 с SHA-256.
// Возвращает собственные bytes либо ошибку схемы/координат. Durability обеспечивает
// caller: сначала Sync данных набора, затем атомарный manifest и Sync каталога.
func EncodeCheckpoint(c Checkpoint) ([]byte, error) {
	if err := c.valid(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(c)
	if err != nil || len(body) > (64<<10)-40 {
		return nil, ErrCheckpointCorrupt
	}
	data := make([]byte, 40, len(body)+40)
	copy(data[:4], "USC1")
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(body)))
	digest := sha256.Sum256(body)
	copy(data[8:40], digest[:])
	return append(data, body...), nil
}

// DecodeCheckpoint проверяет ограниченный data до разбора и возвращает c либо
// ошибку схемы/целостности, не изменяя вход. Чужое/неизвестное поколение caller
// сохраняет для обследования вместо перезаписи.
func DecodeCheckpoint(data []byte) (Checkpoint, error) {
	if len(data) < 40 || len(data) > 64<<10 || string(data[:4]) != "USC1" || uint64(binary.LittleEndian.Uint32(data[4:8])) != uint64(len(data)-40) {
		return Checkpoint{}, ErrCheckpointCorrupt
	}
	digest := sha256.Sum256(data[40:])
	if !bytes.Equal(data[8:40], digest[:]) {
		return Checkpoint{}, ErrCheckpointCorrupt
	}
	var c Checkpoint
	decoder := json.NewDecoder(bytes.NewReader(data[40:]))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return Checkpoint{}, ErrCheckpointCorrupt
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return Checkpoint{}, ErrCheckpointCorrupt
	}
	if err := c.valid(); err != nil {
		return Checkpoint{}, err
	}
	return c, nil
}

// PrefixReader читает закреплённый source/root через worker. ReadAt получает ctx,
// заимствованный data и нулевой raw offset, возвращая число bytes/ошибку.
type PrefixReader interface {
	ReadAt(context.Context, []byte, int64) (int, error)
}

// sameSearchVersion сопоставляет root/revision либо наблюдаемую SourceVersion.
func sameSearchVersion(a, b SearchVersion) bool {
	if a.DocumentID != b.DocumentID || a.RootID != b.RootID || a.Revision != b.Revision || (a.Source == nil) != (b.Source == nil) {
		return false
	}
	return a.Source == nil || a.Source.ObservedEqual(*b.Source)
}

// VerifyResume проверяет c, свежую version, query и весь подтверждённый префикс
// reader только после настоящего restart. ctx задаёт отмену, progress (если задан)
// получает done/total raw bytes и может остановить проверку. Возвращает SHA-256
// состояние для продолжения с ConfirmedRaw либо ошибку/StaleSource, не дописывая
// store. Стоимость O(processed bytes), рабочая память 64 КиБ; живые порции поиска
// не вызывают эту функцию и не перехешируют старый префикс.
func (c Checkpoint) VerifyResume(ctx context.Context, reader PrefixReader, version SearchVersion, query [32]byte, progress func(done, total uint64) error) (hash.Hash, error) {
	if ctx == nil || reader == nil {
		return nil, ErrInvalid
	}
	if err := c.valid(); err != nil {
		return nil, err
	}
	if query != c.QuerySHA256 || !sameSearchVersion(c.Version, version) {
		return nil, source.ErrStaleSource
	}
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	for offset := uint64(0); offset < c.ConfirmedRaw; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		count := min(uint64(len(buffer)), c.ConfirmedRaw-offset)
		n, err := reader.ReadAt(ctx, buffer[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if n != int(count) {
			return nil, source.ErrStaleSource
		}
		_, _ = hash.Write(buffer[:n])
		offset += uint64(n)
		if progress != nil {
			if err = progress(offset, c.ConfirmedRaw); err != nil {
				return nil, err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !bytes.Equal(hash.Sum(nil), c.PrefixSHA256[:]) {
		return nil, source.ErrStaleSource
	}
	return hash, nil
}
