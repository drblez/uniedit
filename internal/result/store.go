package result

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"hash/crc32"
	"io"
	"math"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

const (
	// headerBytes и commitBytes задают фиксированную схему, а не предел набора.
	headerBytes = 64
	// commitBytes — 96 bytes одной устойчивой записи commit ledger.
	commitBytes = 96
	// MaxBatchRows/MaxBatchBytes ограничивают только одну рабочую порцию metadata.
	MaxBatchRows = 256
	// MaxBatchBytes ограничивает metadata одного batch 256 КиБ, не весь набор.
	MaxBatchBytes = 256 << 10
	// CacheBudget ограничивает resident metadata; весь набор остаётся на диске.
	CacheBudget = 8 << 20
	// payloadFrameBytes сохраняет O(1) перевод логического offset в framed файл.
	payloadFrameBytes = 64 << 10
)

// resultCRC защищает кадры payload/metadata и Commit записи от повреждения.
var resultCRC = crc32.MakeTable(crc32.Castagnoli)

// batchBoundary закрепляет один полный durable пакет metadata.
type batchBoundary struct {
	metadataOffset, metadataLength uint64
	first, rows, matchesBefore     uint64
	matches, payloadEnd            uint64
	metadataSHA                    [32]byte
}

// cachedBatch удерживает только framed bytes, без массива Qt/Go объектов набора.
type cachedBatch struct {
	ordinal uint64
	data    []byte
}

// Store владеет append состоянием трёх backend, но не их дескрипторами.
// После ошибки Write/Sync новые записи запрещены; прежний подтверждённый префикс
// читается. Open возвращает read-only поколение для восстановления/экспорта.
type Store struct {
	// mu сериализует запись и кэш; callbacks чтения выполняются без удержания mu.
	mu sync.Mutex
	// files/identity закреплены при Create/Open и не заменяются после публикации.
	files    Backends
	identity Identity
	// boundary описывает durable префикс; written включает ещё не закреплённый payload.
	boundary Boundary
	written  uint64
	batches  uint64
	// failed/readOnly/tail запрещают неоднозначное продолжение записи.
	failed, readOnly, tail bool
	// cache/lru/cacheBytes удерживают не более CacheBudget, включая учёт записей map/list.
	cache      map[uint64]*list.Element
	lru        *list.List
	cacheBytes uint64
	// writeBuffer переиспользует один framed payload буфер между строками.
	writeBuffer []byte
	// payloadBuffer объединяет мелкие framed blobs; flushed — их физический durable
	// кандидат. written включает staged bytes, Boundary требует последующего Sync.
	payloadBuffer []byte
	flushed       uint64
	// activeRanges запрещает interleaving framed blobs при push-вводе одной строки.
	activeRanges *RangesWriter
	// staged/indexBuffer — ещё не опубликованная группа bounded metadata пакетов.
	// Индекс удерживается до Sync payload/metadata, поэтому crash не объявляет
	// неподтверждённые данные полным префиксом. Буфер ≤256 КиБ независимо от набора.
	staged      Boundary
	indexBuffer []byte
	// recentPayload переиспользует immutable blob подряд повторяющихся коротких
	// строк через точное сравнение, без hash collision и массива всех текстов.
	recentPayload []byte
	recentRef     PayloadRef
	// pageHint ускоряет последовательный экспорт без RAM индекса всех пакетов.
	pageHint     uint64
	havePageHint bool
	// recentRead — один проверенный полный короткий blob для повторных ссылок.
	// Вызывающий получает отдельную borrowed копию; mutable bytes не выдаются.
	recentRead    []byte
	recentReadRef PayloadRef
}

// StoreStats раскрывает только ограниченные счётчики и состояние, без поискового текста.
type StoreStats struct {
	// CacheBytes включает запас на map/list; Batches не является RAM массивом пакетов.
	CacheBytes, Batches uint64
	// Failed запрещает запись, ReadOnly означает Open, Tail отмечает оборванный Commit.
	Failed, ReadOnly, Tail bool
}

// valid проверяет принадлежность поколению до записи первого заголовка.
func (id Identity) valid() bool {
	return id.SetID != 0 && id.Generation != 0 && id.QuerySHA256 != [32]byte{}
}

// newStore создаёт только bounded служебные структуры без файловых аллокаций.
func newStore(files Backends, identity Identity) *Store {
	// Постоянный запас 1 МиБ учитывает map capacity после eviction маленьких пакетов:
	// Go map не обязан уменьшаться вместе с числом текущих записей.
	return &Store{files: files, identity: identity, boundary: Boundary{MetadataBytes: headerBytes, PayloadBytes: headerBytes, IndexBytes: headerBytes}, written: headerBytes, flushed: headerBytes, cache: make(map[uint64]*list.Element), lru: list.New(), cacheBytes: 1 << 20}
}

// fileHeader привязывает каждый backend к назначению, запросу и поколению.
func fileHeader(identity Identity, kind byte) [headerBytes]byte {
	var data [headerBytes]byte
	copy(data[:4], "URS1")
	binary.LittleEndian.PutUint16(data[4:6], 1)
	data[6] = kind
	copy(data[8:40], identity.QuerySHA256[:])
	binary.LittleEndian.PutUint64(data[40:48], identity.SetID)
	binary.LittleEndian.PutUint64(data[48:56], identity.Generation)
	binary.LittleEndian.PutUint32(data[60:], crc32.Checksum(data[:60], resultCRC))
	return data
}

// writeExact не повторяет short write: неизвестный хвост обследует владелец recovery.
func writeExact(ctx context.Context, file document.PageBackend, data []byte, offset uint64) error {
	if ctx == nil || file == nil || len(data) > MaxBatchBytes || offset > math.MaxInt64 || uint64(len(data)) > math.MaxInt64-offset {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := file.WriteAt(ctx, data, int64(offset))
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return nil
}

// readExact принимает только полный кадр; EOF внутри подтверждённого диапазона — corruption.
func readExact(ctx context.Context, file document.PageBackend, data []byte, offset uint64) error {
	if ctx == nil || file == nil || len(data) > MaxBatchBytes || offset > math.MaxInt64 || uint64(len(data)) > math.MaxInt64-offset {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := file.ReadAt(ctx, data, int64(offset))
	if err != nil && err != io.EOF {
		return err
	}
	if n != len(data) {
		return ErrCorrupt
	}
	return nil
}

// Create создаёт schema 1 в трёх пустых files, привязывая identity до первой строки.
// ctx ограничивает I/O; возвращает Store либо ошибку проверки/записи/Sync. Backend
// и частичные файлы остаются у caller для обследования, автоматически не удаляются.
func Create(ctx context.Context, files Backends, identity Identity) (*Store, error) {
	if ctx == nil || files.Metadata == nil || files.Payload == nil || files.Index == nil || !identity.valid() {
		return nil, ErrInvalid
	}
	backends := []document.PageBackend{files.Metadata, files.Payload, files.Index}
	for _, file := range backends {
		size, err := file.Size(ctx)
		if err != nil {
			return nil, err
		}
		if size != 0 {
			return nil, ErrInvalid
		}
	}
	for i, file := range backends {
		header := fileHeader(identity, byte(i+1))
		if err := writeExact(ctx, file, header[:], 0); err != nil {
			return nil, err
		}
		if err := file.Sync(ctx); err != nil {
			return nil, err
		}
	}
	return newStore(files, identity), nil
}

// Boundary возвращает копию подтверждённых счётчиков и файловых границ без I/O.
func (s *Store) Boundary() Boundary { s.mu.Lock(); defer s.mu.Unlock(); return s.boundary }

// Identity возвращает неизменяемую принадлежность Store без I/O или заимствования.
func (s *Store) Identity() Identity { return s.identity }

// Stats возвращает ограниченный объём кэша и признаки отказа/восстановления без I/O.
func (s *Store) Stats() StoreStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return StoreStats{CacheBytes: s.cacheBytes, Batches: s.batches, Failed: s.failed, ReadOnly: s.readOnly, Tail: s.tail}
}

// mutable проверяется под mu до любой записи; read-only поколение не продолжается молча.
func (s *Store) mutable() error {
	if s.readOnly {
		return document.ErrReadOnly
	}
	if s.failed {
		return ErrFailed
	}
	return nil
}

// flushPayload сбрасывает один bounded буфер без объявления durability.
func (s *Store) flushPayload(ctx context.Context) error {
	if len(s.payloadBuffer) == 0 {
		return nil
	}
	if err := writeExact(ctx, s.files.Payload, s.payloadBuffer, s.flushed); err != nil {
		return err
	}
	s.flushed += uint64(len(s.payloadBuffer))
	s.payloadBuffer = s.payloadBuffer[:0]
	return nil
}

// stagePayload объединяет соседние frames в записи ≤256 КиБ. Адрес blob остаётся
// неизменным; строка не выполняет отдельный файловый RPC на каждый короткий payload.
func (s *Store) stagePayload(ctx context.Context, data []byte) error {
	if s.payloadBuffer == nil {
		s.payloadBuffer = make([]byte, 0, MaxBatchBytes)
	}
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(cap(s.payloadBuffer)-len(s.payloadBuffer), len(data))
		if uint64(n) > math.MaxInt64-s.written {
			return ErrInvalid
		}
		s.payloadBuffer = append(s.payloadBuffer, data[:n]...)
		s.written += uint64(n)
		data = data[n:]
		if len(s.payloadBuffer) == cap(s.payloadBuffer) {
			if err := s.flushPayload(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

// AppendBytes сохраняет заимствованный data как immutable blob в пределах ctx.
// Возвращает полный PayloadRef/ошибку I/O/состояния; bytes не меняются. Последний
// blob ≤64 КиБ хранится в отдельном bounded buffer и при точном равенстве может
// использоваться повторно; это лишь оптимизация, длинные данные не обрезаются.
func (s *Store) AppendBytes(ctx context.Context, data []byte) (PayloadRef, error) {
	if s == nil || ctx == nil {
		return PayloadRef{}, ErrInvalid
	}
	s.mu.Lock()
	if err := s.mutable(); err != nil {
		s.mu.Unlock()
		return PayloadRef{}, err
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return PayloadRef{}, err
	}
	if s.activeRanges != nil {
		s.mu.Unlock()
		return PayloadRef{}, ErrInvalid
	}
	if s.recentRef.SHA256 != [32]byte{} && bytes.Equal(data, s.recentPayload) {
		ref := s.recentRef
		s.mu.Unlock()
		return ref, nil
	}
	s.mu.Unlock()
	ref, err := s.AppendPayload(ctx, func(emit func([]byte) error) error { return emit(data) })
	if err != nil {
		return ref, err
	}
	if len(data) <= payloadFrameBytes {
		s.mu.Lock()
		s.recentPayload = append(s.recentPayload[:0], data...)
		s.recentRef = ref
		s.mu.Unlock()
	}
	return ref, nil
}

// AppendPayload добавляет полный stream immutable bytes порциями ≤64 КиБ.
// ctx управляет отменой; stream синхронно вызывает emit и не входит повторно в
// writer этого Store. Возвращает адрес/hash blob либо ошибку; после любой ошибки
// записи/stream Store закрывает новые записи, но сохраняет прежний Boundary.
func (s *Store) AppendPayload(ctx context.Context, stream func(func([]byte) error) error) (PayloadRef, error) {
	if s == nil || ctx == nil || stream == nil {
		return PayloadRef{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.mutable(); err != nil {
		return PayloadRef{}, err
	}
	if s.activeRanges != nil {
		return PayloadRef{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return PayloadRef{}, err
	}
	ref := PayloadRef{Offset: s.written}
	hash := sha256.New()
	if s.writeBuffer == nil {
		s.writeBuffer = make([]byte, 8, payloadFrameBytes+8)
	}
	buffer := s.writeBuffer[:8]
	flush := func() error {
		if len(buffer) == 8 {
			return nil
		}
		binary.LittleEndian.PutUint32(buffer[:4], uint32(len(buffer)-8))
		binary.LittleEndian.PutUint32(buffer[4:8], crc32.Checksum(buffer[8:], resultCRC))
		if err := s.stagePayload(ctx, buffer); err != nil {
			return err
		}
		buffer = buffer[:8]
		return nil
	}
	var inputError error
	err := stream(func(data []byte) error {
		if inputError != nil {
			return inputError
		}
		for len(data) > 0 {
			if inputError = ctx.Err(); inputError != nil {
				return inputError
			}
			n := min(cap(buffer)-len(buffer), len(data))
			if uint64(n) > math.MaxUint64-ref.Length {
				inputError = ErrInvalid
				return inputError
			}
			buffer = append(buffer, data[:n]...)
			_, _ = hash.Write(data[:n])
			ref.Length += uint64(n)
			data = data[n:]
			if len(buffer) == cap(buffer) {
				if inputError = flush(); inputError != nil {
					return inputError
				}
			}
		}
		return nil
	})
	if err == nil {
		err = inputError
	}
	if err == nil {
		err = flush()
	}
	if err != nil {
		s.failed = true
		return PayloadRef{}, err
	}
	copy(ref.SHA256[:], hash.Sum(nil))
	return ref, nil
}

// refEnd вычисляет физический конец blob без переполнения и без чтения файла.
func refEnd(ref PayloadRef) (uint64, error) {
	frames := ref.Length / payloadFrameBytes
	if ref.Length%payloadFrameBytes != 0 {
		frames++
	}
	if ref.Offset < headerBytes || ref.Offset > math.MaxInt64 || ref.Length > math.MaxInt64-ref.Offset || frames > (math.MaxInt64-ref.Offset-ref.Length)/8 || ref.SHA256 == [32]byte{} {
		return 0, ErrInvalid
	}
	return ref.Offset + ref.Length + 8*frames, nil
}

// validateRow проверяет координаты/refs до построения metadata кадра.
func validateRow(row ResultRow, payloadEnd uint64) error {
	if row.SourceID == 0 || row.SourceLine == 0 || row.Range.Validate() != nil || row.MatchRangesRef.Count == 0 {
		return ErrInvalid
	}
	version := row.Version
	if version.Source != nil {
		if version.Source.Validate() != nil {
			return ErrInvalid
		}
	} else if version.DocumentID == 0 || version.RootID == 0 || version.Revision == 0 || version.RootID != row.Range.Start.RootID {
		return ErrInvalid
	}
	expectedRevision := version.Revision
	if expectedRevision == 0 && version.Source != nil {
		expectedRevision = document.Revision(version.Source.Generation)
	}
	if row.MatchRangesRef.Revision != expectedRevision || row.MatchRangesRef.RootID != row.Range.Start.RootID {
		return ErrInvalid
	}
	if row.MatchRangesRef.Count > math.MaxUint64/matchRangeBytes || row.MatchRangesRef.Payload.Length != row.MatchRangesRef.Count*matchRangeBytes {
		return ErrInvalid
	}
	for _, ref := range []PayloadRef{row.PayloadRef, row.MatchRangesRef.Payload} {
		end, err := refEnd(ref)
		if err != nil || end > payloadEnd {
			return ErrInvalid
		}
	}
	return nil
}

// encodeCommit защищает все координаты пакета и hash metadata в одном CRC кадре.
func encodeCommit(batch batchBoundary) [commitBytes]byte {
	var data [commitBytes]byte
	copy(data[:4], "URC1")
	for i, value := range []uint64{batch.metadataOffset, batch.metadataLength, batch.first, batch.rows, batch.matchesBefore, batch.matches, batch.payloadEnd} {
		binary.LittleEndian.PutUint64(data[4+i*8:], value)
	}
	copy(data[60:92], batch.metadataSHA[:])
	binary.LittleEndian.PutUint32(data[92:], crc32.Checksum(data[:92], resultCRC))
	return data
}

// decodeCommit не принимает повреждённый/неполный пакет как durable границу.
func decodeCommit(data []byte) (batchBoundary, error) {
	if len(data) != commitBytes || string(data[:4]) != "URC1" || crc32.Checksum(data[:92], resultCRC) != binary.LittleEndian.Uint32(data[92:]) {
		return batchBoundary{}, ErrCorrupt
	}
	batch := batchBoundary{metadataOffset: binary.LittleEndian.Uint64(data[4:]), metadataLength: binary.LittleEndian.Uint64(data[12:]), first: binary.LittleEndian.Uint64(data[20:]), rows: binary.LittleEndian.Uint64(data[28:]), matchesBefore: binary.LittleEndian.Uint64(data[36:]), matches: binary.LittleEndian.Uint64(data[44:]), payloadEnd: binary.LittleEndian.Uint64(data[52:])}
	copy(batch.metadataSHA[:], data[60:92])
	if batch.metadataOffset < headerBytes || batch.metadataLength == 0 || batch.metadataLength > MaxBatchBytes || batch.rows == 0 || batch.rows > MaxBatchRows || batch.rows > math.MaxUint64-batch.first || batch.matches > math.MaxUint64-batch.matchesBefore || batch.payloadEnd < headerBytes {
		return batchBoundary{}, ErrCorrupt
	}
	return batch, nil
}

// CommitBatch закрепляет rows одной последовательной порцией ≤256 строк/256 КиБ.
// ctx ограничивает файловые шаги. Payload Sync предшествует metadata Sync, затем
// пишется и Sync индекс. Boundary меняется только после всех успешных барьеров.
// Ошибка никогда не подменяется Completed; повтор после Write/Sync запрещён.
func (s *Store) CommitBatch(ctx context.Context, rows []ResultRow) error {
	if s == nil || ctx == nil || len(rows) == 0 || len(rows) > MaxBatchRows {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.stageBatch(ctx, rows); err != nil {
		return err
	}
	return s.commitStaged(ctx)
}

// StageBatch записывает одну порцию rows ≤256 строк/256 КиБ как непубликуемый
// draft. ctx ограничивает I/O; rows не сохраняются. Возвращает full=true, когда
// перед следующей порцией необходим CommitStaged, либо ошибку. RAM индекса
// ограничена 256 КиБ, metadata пишется сразу; Boundary не меняется до всех Sync.
func (s *Store) StageBatch(ctx context.Context, rows []ResultRow) (full bool, err error) {
	if s == nil || ctx == nil || len(rows) == 0 || len(rows) > MaxBatchRows {
		return false, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stageBatch(ctx, rows)
}

// stageBatch удерживает mu; не пишет Commit запись до барьеров durability.
func (s *Store) stageBatch(ctx context.Context, rows []ResultRow) (bool, error) {
	if err := s.mutable(); err != nil {
		return false, err
	}
	if s.activeRanges != nil || len(s.indexBuffer)+commitBytes > MaxBatchBytes {
		return false, ErrInvalid
	}
	boundary := s.boundary
	if len(s.indexBuffer) > 0 {
		boundary = s.staged
	}
	if uint64(len(rows)) > math.MaxUint64-boundary.Rows {
		return false, ErrInvalid
	}
	data := make([]byte, 0, MaxBatchBytes)
	matches := uint64(0)
	for _, row := range rows {
		if err := validateRow(row, s.written); err != nil {
			return false, err
		}
		if row.MatchRangesRef.Count > math.MaxUint64-matches || matches+row.MatchRangesRef.Count > math.MaxUint64-boundary.Matches {
			return false, ErrInvalid
		}
		matches += row.MatchRangesRef.Count
		size := rowCoreBytes + 8
		if row.Version.Source != nil {
			size += rowSourceBytes
		}
		if size > MaxBatchBytes-len(data) {
			return false, ErrInvalid
		}
		data = appendRowFrame(data, row)
	}
	if uint64(len(data)) > math.MaxInt64-boundary.MetadataBytes || boundary.IndexBytes > math.MaxInt64-commitBytes {
		return false, ErrInvalid
	}
	batch := batchBoundary{metadataOffset: boundary.MetadataBytes, metadataLength: uint64(len(data)), first: boundary.Rows, rows: uint64(len(rows)), matchesBefore: boundary.Matches, matches: matches, payloadEnd: s.written, metadataSHA: sha256.Sum256(data)}
	commit := encodeCommit(batch)
	if err := writeExact(ctx, s.files.Metadata, data, batch.metadataOffset); err != nil {
		s.failed = true
		return false, err
	}
	if s.indexBuffer == nil {
		s.indexBuffer = make([]byte, 0, MaxBatchBytes)
	}
	s.indexBuffer = append(s.indexBuffer, commit[:]...)
	s.staged = Boundary{Rows: batch.first + batch.rows, Matches: batch.matchesBefore + batch.matches, MetadataBytes: batch.metadataOffset + batch.metadataLength, PayloadBytes: batch.payloadEnd, IndexBytes: boundary.IndexBytes + commitBytes}
	s.cacheBatch(s.batches+uint64(len(s.indexBuffer)/commitBytes)-1, data)
	return len(s.indexBuffer)+commitBytes > MaxBatchBytes, nil
}

// CommitStaged закрепляет все полные StageBatch одной группой. ctx задаёт I/O
// deadlines; сначала Sync payload, затем Sync metadata, Write+Sync индекса.
// Возвращает ошибку без продвижения Boundary; слепой повтор после отказа запрещён.
// Пустая группа не пишет фиктивный Commit. Полный schema-1 формат не изменяется.
func (s *Store) CommitStaged(ctx context.Context) error {
	if s == nil || ctx == nil {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitStaged(ctx)
}

// commitStaged вызывается под mu, сохраняя прежнюю durable Boundary при отказе.
func (s *Store) commitStaged(ctx context.Context) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.activeRanges != nil {
		return ErrInvalid
	}
	if len(s.indexBuffer) == 0 {
		return nil
	}
	steps := []func() error{
		func() error { return s.flushPayload(ctx) },
		func() error { return s.files.Payload.Sync(ctx) },
		func() error { return s.files.Metadata.Sync(ctx) },
		func() error { return writeExact(ctx, s.files.Index, s.indexBuffer, s.boundary.IndexBytes) },
		func() error { return s.files.Index.Sync(ctx) },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			s.failed = true
			return err
		}
	}
	s.boundary = s.staged
	s.batches += uint64(len(s.indexBuffer) / commitBytes)
	s.indexBuffer = s.indexBuffer[:0]
	s.staged = Boundary{}
	return nil
}
