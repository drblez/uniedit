package result

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"hash"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// incompleteExportHeader явно отделяет полный экспорт частичного набора от полного поиска.
const incompleteExportHeader = "# Неполный набор результатов\n"

// Export — однопоточный владелец одной операции вывода; Resume создаёт нового owner
// после подтверждённой остановки прошлого. Полный набор или выбор в RAM не хранится.
type Export struct {
	// store/files/plan остаются закреплены до Published либо явного Discard.
	store *Store
	files ExportIO
	plan  ExportPlan
	// checkpoint — только последняя подтверждённая точка, без неподтверждённых bytes.
	checkpoint ExportCheckpoint
	// now позволяет воспроизводить секундную границу, resumed требует проверки префикса.
	now     func() time.Time
	resumed bool
	failed  bool
	// text формирует bytes без знания temp/checkpoint/clipboard.
	text *exportText
}

// exportText — общий потоковый formatter immutable набора и disk/native выбора.
type exportText struct {
	store    *Store
	plan     ExportPlan
	selected func(context.Context, ExportSelection, uint64) (uint64, error)
	name     func(context.Context, uint64) (string, error)
	// rowCache удерживает единственную metadata строку текущего ordinal.
	rowCache   ResultRow
	rowOrdinal uint64
	haveRow    bool
	// prefixCache хранит имя только текущей строки; длинный prefix выдаётся порциями.
	prefixCache []byte
	// page удерживает одну bounded metadata страницу, sourcePrefix — одно имя.
	page         []ResultRow
	pageFirst    uint64
	sourceID     uint64
	sourcePrefix []byte
}

// newExportText заимствует чтение выбранных ID и необязательных имён источника.
func newExportText(store *Store, plan ExportPlan, files ExportIO) *exportText {
	t := &exportText{store: store, plan: plan, selected: files.SelectedRow}
	if namer, ok := files.(ExportSourceNamer); ok {
		t.name = namer.SourceName
	}
	return t
}

// verifyExportBoundary проверяет, что plan ссылается на настоящий полный Commit,
// даже если живой поиск с тех пор дописал новые строки в тот же Store.
func (s *Store) verifyExportBoundary(ctx context.Context, plan ExportPlan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if plan.Store != s.identity || plan.Boundary.IndexBytes > s.boundary.IndexBytes || (plan.Boundary.IndexBytes-headerBytes)%commitBytes != 0 {
		return ErrExportRecovery
	}
	if plan.Boundary.IndexBytes == headerBytes {
		if plan.Boundary != (Boundary{MetadataBytes: headerBytes, PayloadBytes: headerBytes, IndexBytes: headerBytes}) {
			return ErrExportRecovery
		}
		return nil
	}
	batch, err := s.readCommit(ctx, (plan.Boundary.IndexBytes-headerBytes)/commitBytes-1)
	if err != nil {
		return err
	}
	boundary := Boundary{Rows: batch.first + batch.rows, Matches: batch.matchesBefore + batch.matches, MetadataBytes: batch.metadataOffset + batch.metadataLength, PayloadBytes: batch.payloadEnd, IndexBytes: plan.Boundary.IndexBytes}
	if boundary != plan.Boundary {
		return ErrExportRecovery
	}
	return nil
}

// StartExport закрепляет plan и создаёт первую точку на свежем собственном temp.
// ctx ограничивает I/O, store предоставляет immutable bytes, files — capability
// назначения/pin/manifest. now=nil использует системные часы. Возвращает Export
// либо ошибку; частично созданный pin/temp не удаляется автоматически при отказе.
func StartExport(ctx context.Context, store *Store, files ExportIO, plan ExportPlan, now func() time.Time) (*Export, error) {
	if ctx == nil || store == nil || files == nil || !plan.valid() {
		return nil, ErrInvalid
	}
	if plan.Format == "file-text-v1" {
		if _, ok := files.(ExportSourceNamer); !ok {
			return nil, ErrInvalid
		}
	}
	if err := store.verifyExportBoundary(ctx, plan); err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	if err := files.Pin(ctx, plan); err != nil {
		return nil, err
	}
	if err := files.VerifyPins(ctx, plan); err != nil {
		return nil, err
	}
	objects, err := files.Objects(ctx)
	if err != nil {
		return nil, err
	}
	if !objects.Quiescent || objects.TempBytes != 0 || objects.Directory.Validate() != nil || objects.Temp.Validate() != nil || objects.TransactionDirectory != (source.FileIdentity{}) && objects.TransactionDirectory.Validate() != nil {
		return nil, ErrExportRecovery
	}
	e := &Export{store: store, files: files, plan: plan, now: now, text: newExportText(store, plan, files)}
	c := ExportCheckpoint{Schema: 1, Plan: plan, Directory: objects.Directory, Temp: objects.Temp, TransactionDirectory: objects.TransactionDirectory, Cursor: ExportCursor{Phase: "Header"}, Stage: "Prepared", PrefixSHA256: sha256.Sum256(nil)}
	if err = files.Sync(ctx); err != nil {
		return nil, err
	}
	if err = e.persist(ctx, c); err != nil {
		return nil, err
	}
	return e, nil
}

// ResumeExport загружает manifest и проверяет неизменность plan/pin/поколения.
// ctx задаёт отмену, store/files — прежние закреплённые данные, now — часы либо nil.
// Возвращает новый owner; весь output prefix проверяется Run до truncate/записи.
// Чужой plan/manifest не исправляется и не удаляется.
func ResumeExport(ctx context.Context, store *Store, files ExportIO, plan ExportPlan, now func() time.Time) (*Export, error) {
	if ctx == nil || store == nil || files == nil || !plan.valid() {
		return nil, ErrInvalid
	}
	if plan.Format == "file-text-v1" {
		if _, ok := files.(ExportSourceNamer); !ok {
			return nil, ErrInvalid
		}
	}
	data, err := files.LoadCheckpoint(ctx)
	if err != nil {
		return nil, err
	}
	c, err := DecodeExportCheckpoint(data)
	if err != nil {
		return nil, err
	}
	// Все поля plan сравнимы, включая SHA выбора/версии и Directory destination path.
	if c.Plan != plan {
		return nil, ErrExportRecovery
	}
	if err = store.verifyExportBoundary(ctx, plan); err != nil {
		return nil, err
	}
	if c.Stage != "Published" && c.Stage != "Discarded" {
		if err = files.VerifyPins(ctx, plan); err != nil {
			return nil, err
		}
	}
	if now == nil {
		now = time.Now
	}
	return &Export{store: store, files: files, plan: plan, checkpoint: c, now: now, resumed: true, text: newExportText(store, plan, files)}, nil
}

// Checkpoint возвращает только подтверждённое состояние без файловых вызовов.
func (e *Export) Checkpoint() ExportCheckpoint { return e.checkpoint }

// persist обновляет in-memory checkpoint только после атомарного durable manifest.
func (e *Export) persist(ctx context.Context, c ExportCheckpoint) error {
	data, err := EncodeExportCheckpoint(c)
	if err != nil {
		return err
	}
	if err = e.files.SaveCheckpoint(ctx, data); err != nil {
		return err
	}
	e.checkpoint = c
	return nil
}

// verifyPrefix выполняет O(confirmed bytes) только после настоящего restart.
// Возвращаемый hash продолжается с сохранённой границы, не создавая второй проход.
func (e *Export) verifyPrefix(ctx context.Context, progress func(done, total uint64) error) (hash.Hash, error) {
	c := e.checkpoint
	objects, err := e.files.Objects(ctx)
	if err != nil {
		return nil, err
	}
	if !objects.Quiescent || objects.Directory != c.Directory || objects.TransactionDirectory != c.TransactionDirectory || objects.Temp != c.Temp || objects.TempBytes < c.ConfirmedOutputBytes {
		return nil, ErrExportRecovery
	}
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	for offset := uint64(0); offset < c.ConfirmedOutputBytes; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		count := min(uint64(len(buffer)), c.ConfirmedOutputBytes-offset)
		n, err := e.files.ReadAt(ctx, buffer[:count], int64(offset))
		if err != nil && err != io.EOF {
			return nil, err
		}
		if n != int(count) {
			return nil, ErrExportRecovery
		}
		_, _ = hash.Write(buffer[:n])
		offset += uint64(n)
		if progress != nil {
			if err = progress(offset, c.ConfirmedOutputBytes); err != nil {
				return nil, err
			}
		}
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if !bytes.Equal(hash.Sum(nil), c.PrefixSHA256[:]) {
		return nil, ErrExportRecovery
	}
	if objects.TempBytes > c.ConfirmedOutputBytes {
		if err = e.files.Truncate(ctx, c.ConfirmedOutputBytes); err != nil {
			return nil, err
		}
	}
	return hash, nil
}

// row удерживает одну metadata строку без массива полного/выбранного набора.
func (e *exportText) row(ctx context.Context, ordinal uint64) (ResultRow, error) {
	if e.haveRow && e.rowOrdinal == ordinal {
		return e.rowCache, nil
	}
	if ordinal >= e.plan.Selection.Rows {
		return ResultRow{}, ErrExportRecovery
	}
	id := ordinal
	if !e.plan.Selection.All {
		var err error
		id, err = e.selected(ctx, e.plan.Selection, ordinal)
		if err != nil {
			return ResultRow{}, err
		}
	}
	if id >= e.plan.Boundary.Rows {
		return ResultRow{}, ErrExportRecovery
	}
	if id < e.pageFirst || id-e.pageFirst >= uint64(len(e.page)) {
		rows, err := e.store.ReadPage(ctx, id, MaxBatchRows)
		if err != nil {
			return ResultRow{}, err
		}
		if len(rows) == 0 {
			return ResultRow{}, ErrExportRecovery
		}
		e.page, e.pageFirst = rows, id
	}
	e.rowCache, e.rowOrdinal, e.haveRow = e.page[id-e.pageFirst], ordinal, true
	e.prefixCache = nil
	return e.rowCache, nil
}

// prefix получает один immutable source label и экранирует переводы строк/кавычки
// до добавления исходного номера. Payload строки никогда не сокращается.
func (e *exportText) prefix(ctx context.Context, row ResultRow) ([]byte, error) {
	if e.prefixCache != nil {
		return e.prefixCache, nil
	}
	var prefix []byte
	if e.plan.Format == "file-text-v1" {
		if row.SourceID > e.plan.SourceLedger.Sources {
			return nil, ErrExportRecovery
		}
		if e.name == nil {
			return nil, ErrExportRecovery
		}
		if e.sourceID != row.SourceID {
			name, err := e.name(ctx, row.SourceID)
			if err != nil {
				return nil, err
			}
			if name == "" || !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
				return nil, ErrExportRecovery
			}
			encoded, err := json.Marshal(name)
			if err != nil {
				return nil, ErrExportRecovery
			}
			e.sourcePrefix = encoded
			e.sourceID = row.SourceID
		}
		prefix = append(prefix, e.sourcePrefix...)
	} else {
		prefix = strconv.AppendUint(nil, row.SourceID, 10)
	}
	prefix = append(prefix, ':')
	prefix = strconv.AppendUint(prefix, row.SourceLine, 10)
	prefix = append(prefix, '\t')
	e.prefixCache = prefix
	return prefix, nil
}

// nextPart возвращает ограниченную порцию вывода и следующую точную позицию.
// Порция заканчивается на границе единицы проекции UTF-8; payload в ней — байты
// проекции строки и может содержать недопустимые байты. Искусственная граница
// порции не становится строкой экспортируемого документа.
func (e *exportText) nextPart(ctx context.Context, cursor ExportCursor) ([]byte, ExportCursor, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, cursor, err
		}
		switch cursor.Phase {
		case "Header":
			header := ""
			if e.plan.Completeness != Completed {
				header = incompleteExportHeader
			}
			if cursor.Offset > uint64(len(header)) || cursor.Offset < uint64(len(header)) && !utf8.RuneStart(header[cursor.Offset]) {
				return nil, cursor, ErrExportRecovery
			}
			data := []byte(header[cursor.Offset:])
			cursor.Phase, cursor.Offset = "Prefix", 0
			if len(data) > 0 {
				return data, cursor, nil
			}
		case "Prefix":
			if cursor.Row == e.plan.Selection.Rows {
				cursor.Phase, cursor.Offset = "Done", 0
				return nil, cursor, nil
			}
			row, err := e.row(ctx, cursor.Row)
			if err != nil {
				return nil, cursor, err
			}
			prefix, err := e.prefix(ctx, row)
			if err != nil {
				return nil, cursor, err
			}
			if cursor.Offset > uint64(len(prefix)) || cursor.Offset < uint64(len(prefix)) && !utf8.RuneStart(prefix[cursor.Offset]) {
				return nil, cursor, ErrExportRecovery
			}
			end := min(uint64(len(prefix)), cursor.Offset+(64<<10))
			for end < uint64(len(prefix)) && !utf8.RuneStart(prefix[end]) {
				end--
			}
			data := prefix[cursor.Offset:end]
			cursor.Offset = end
			if end == uint64(len(prefix)) {
				cursor.Phase, cursor.Offset = "Payload", 0
			}
			return data, cursor, nil
		case "Payload":
			row, err := e.row(ctx, cursor.Row)
			if err != nil {
				return nil, cursor, err
			}
			if cursor.Offset > row.PayloadRef.Length {
				return nil, cursor, ErrExportRecovery
			}
			if cursor.Offset == row.PayloadRef.Length {
				cursor.Phase, cursor.Offset = "Newline", 0
				continue
			}
			length := min(uint64(64<<10)+utf8.UTFMax-1, row.PayloadRef.Length-cursor.Offset)
			data := make([]byte, 0, length)
			if err = e.store.ReadPayload(ctx, row.PayloadRef, cursor.Offset, length, func(part []byte) error { data = append(data, part...); return nil }); err != nil {
				return nil, cursor, err
			}
			// Payload — байты проекции строки, включая недопустимые; они пишутся без
			// изменений. Порция режется по UnitBoundary, чтобы не разрывать корректную
			// последовательность; до 3 байтов после предела отличают её от недопустимых
			// байтов. Граница ищется не дальше 3 байтов назад от 64 КиБ, а конец
			// payload всегда граница, поэтому порция не бывает пустой.
			end := source.UnitBoundary(document.UTF8, data, min(len(data), 64<<10))
			cursor.Offset += uint64(end)
			return data[:end], cursor, nil
		case "Newline":
			if cursor.Offset != 0 || cursor.Row >= e.plan.Selection.Rows {
				return nil, cursor, ErrExportRecovery
			}
			cursor.Row++
			cursor.Phase = "Prefix"
			return []byte{'\n'}, cursor, nil
		case "Done":
			return nil, cursor, nil
		default:
			return nil, cursor, ErrExportRecovery
		}
	}
}

// savePosition соблюдает порядок temp Sync → atomic manifest → directory Sync.
func (e *Export) savePosition(ctx context.Context, cursor ExportCursor, outputBytes uint64, hash hash.Hash) error {
	if err := e.files.Sync(ctx); err != nil {
		return err
	}
	c := e.checkpoint
	c.Cursor, c.ConfirmedOutputBytes = cursor, outputBytes
	copy(c.PrefixSHA256[:], hash.Sum(nil))
	return e.persist(ctx, c)
}

// finishPublication повторяет Publish только после положительного обследования
// отсутствия публикации и принадлежности полного temp; неизвестный исход — ошибка.
func (e *Export) finishPublication(ctx context.Context, resume bool) error {
	if e.checkpoint.Stage == "Published" {
		return e.files.ReleasePins(ctx, e.plan)
	}
	if resume {
		published, err := e.files.Published(ctx, e.checkpoint)
		if err != nil {
			return err
		}
		if !published {
			if err = e.files.Publish(ctx, e.checkpoint); err != nil {
				return err
			}
		}
	} else if err := e.files.Publish(ctx, e.checkpoint); err != nil {
		return err
	}
	if err := e.files.SyncPublished(ctx); err != nil {
		return err
	}
	c := e.checkpoint
	c.Stage = "Published"
	if err := e.persist(ctx, c); err != nil {
		return err
	}
	return e.files.ReleasePins(ctx, e.plan)
}

// Run продолжает export до публикации либо первого отказа. ctx задаёт отмену,
// progress (если задан) получает bytes проверки resume, без текста/путей.
// Контрольная точка начинается после 1 МиБ либо 1 с работы; Temp Sync может
// занимать собственный I/O budget. Возвращает nil только после durable no-clobber
// публикации и освобождения pin. После ошибки owner не переиспользуется: Resume
// проверяет последнее подтверждённое состояние после quiescence прежнего I/O.
func (e *Export) Run(ctx context.Context, progress func(done, total uint64) error) (failure error) {
	if e == nil || ctx == nil || e.failed {
		return ErrInvalid
	}
	defer func() {
		if failure != nil {
			e.failed = true
		}
	}()
	if e.checkpoint.Stage == "Discarding" || e.checkpoint.Stage == "Discarded" {
		return e.Discard(ctx)
	}
	if e.checkpoint.Stage != "Prepared" {
		return e.finishPublication(ctx, true)
	}
	hash := hash.Hash(sha256.New())
	if e.resumed {
		var err error
		hash, err = e.verifyPrefix(ctx, progress)
		if err != nil {
			return err
		}
	}
	cursor := e.checkpoint.Cursor
	outputBytes := e.checkpoint.ConfirmedOutputBytes
	// Составные prefix/text/LF не создают отдельный RPC каждый. Буфер принадлежит
	// этому owner и сбрасывается до Sync/checkpoint; cursor никогда не опережает
	// durable temp. Ошибка/Cancel оставляет прежнюю checkpoint для Resume.
	buffer := make([]byte, 0, MaxBatchBytes)
	writtenBytes := outputBytes
	flush := func() error {
		if len(buffer) == 0 {
			return ctx.Err()
		}
		n, err := e.files.WriteAt(ctx, buffer, int64(writtenBytes))
		if err != nil {
			return err
		}
		if n != len(buffer) {
			return io.ErrShortWrite
		}
		writtenBytes += uint64(n)
		buffer = buffer[:0]
		return nil
	}
	lastSavedBytes, lastSavedAt := outputBytes, e.now()
	for {
		part, next, err := e.text.nextPart(ctx, cursor)
		if err != nil {
			return err
		}
		if len(part) > 0 {
			if uint64(len(part)) > math.MaxInt64-outputBytes {
				return ErrInvalid
			}
			for rest := part; len(rest) > 0; {
				n := min(cap(buffer)-len(buffer), len(rest))
				buffer = append(buffer, rest[:n]...)
				rest = rest[n:]
				if len(buffer) == cap(buffer) {
					if err = flush(); err != nil {
						return err
					}
				}
			}
			_, _ = hash.Write(part)
			outputBytes += uint64(len(part))
		}
		cursor = next
		if outputBytes-lastSavedBytes >= 1<<20 || e.now().Sub(lastSavedAt) >= time.Second || cursor.Phase == "Done" {
			if err = flush(); err != nil {
				return err
			}
			if err = e.savePosition(ctx, cursor, outputBytes, hash); err != nil {
				return err
			}
			lastSavedBytes, lastSavedAt = outputBytes, e.now()
		}
		if cursor.Phase == "Done" {
			break
		}
	}
	if err := e.files.CloseTemp(ctx); err != nil {
		return err
	}
	c := e.checkpoint
	c.Stage = "Publishing"
	if err := e.persist(ctx, c); err != nil {
		return err
	}
	return e.finishPublication(ctx, false)
}

// Discard сохраняет явное решение пользователя до cleanup собственных участников,
// затем освобождает pin. ctx ограничивает I/O; Publishing обследуется backend
// без удаления destination. Discarding/Discarded можно повторить после crash.
func (e *Export) Discard(ctx context.Context) error {
	if e == nil || ctx == nil {
		return ErrExportRecovery
	}
	if e.checkpoint.Stage == "Published" {
		return e.files.ReleasePins(ctx, e.plan)
	}
	if e.checkpoint.Stage == "Discarded" {
		return e.files.ReleasePins(ctx, e.plan)
	}
	if e.checkpoint.Stage != "Discarding" {
		objects, err := e.files.Objects(ctx)
		if err != nil {
			return err
		}
		if !objects.Quiescent || objects.Directory != e.checkpoint.Directory || objects.TransactionDirectory != e.checkpoint.TransactionDirectory || objects.Temp != e.checkpoint.Temp {
			return ErrExportRecovery
		}
		point := e.checkpoint
		point.Stage = "Discarding"
		if err = e.persist(ctx, point); err != nil {
			return err
		}
	}
	if err := e.files.DiscardOwn(ctx, e.checkpoint); err != nil {
		return err
	}
	point := e.checkpoint
	point.Stage = "Discarded"
	if err := e.persist(ctx, point); err != nil {
		return err
	}
	return e.files.ReleasePins(ctx, e.plan)
}
