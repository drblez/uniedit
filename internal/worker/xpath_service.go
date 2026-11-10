package worker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/structured"
	"io"
	"math"
	"sort"
	"time"
)

// XPathCommand вычисляет optional XPath только в ограниченном Bulk worker.
const XPathCommand = "XPath"

// XPathArgs закрепляет два immutable файла того же worker: UTF-8 и JSON query.
// MemoryBytes — parent admission всех transient allocations, BudgetNanos — watchdog.
type XPathArgs struct {
	Input, Query, Output PatternReference
	MemoryBytes          uint64
	BudgetNanos          int64
}

// xpathServiceError отображает доменные ошибки в закрытые безопасные IPC коды.
type xpathServiceError struct{ cause error }

// Error возвращает фиксированное безопасное описание XPath отказа без query/XML.
func (e xpathServiceError) Error() string { return "ошибка XPath запроса" }

// Unwrap возвращает сохранённую исходную причину для errors.Is/As.
// Полученную ошибку нельзя сериализовать в журнал без фильтрации чувствительных данных.
func (e xpathServiceError) Unwrap() error { return e.cause }

// WorkerErrorCode возвращает NoMemory для отказа admission, InvalidRequest
// для неверного XPath и пустую строку для остальных причин. Исходные query/
// XML/путь не входят в код; cause сохраняется для ошибок контекста отдельно.
func (e xpathServiceError) WorkerErrorCode() string {
	if errors.Is(e.cause, structured.ErrTreeResource) || errors.Is(e.cause, search.ErrResource) {
		return "NoMemory"
	}
	if errors.Is(e.cause, structured.ErrXPath) {
		return "InvalidRequest"
	}
	return ""
}

// loadXPathFile читает admitted immutable диапазон controlled capability.
func loadXPathFile(ctx context.Context, service *platform.IOService, ref PatternReference, admit structured.Admission) ([]byte, error) {
	if ref.Handle == 0 || ref.Offset > math.MaxInt64 || ref.Length > math.MaxInt64-ref.Offset || ref.Length > uint64(math.MaxInt) {
		return nil, ErrProtocol
	}
	release, err := admit(ctx, ref.Length)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, structured.ErrTreeResource
	}
	defer release()
	file, err := service.ProjectionFile(ref.Handle)
	if err != nil {
		return nil, err
	}
	size, err := file.Size(ctx)
	if err != nil {
		return nil, err
	}
	if ref.Offset > size || ref.Length > size-ref.Offset {
		return nil, ErrProtocol
	}
	data := make([]byte, int(ref.Length))
	for offset := uint64(0); offset < ref.Length; {
		end := min(ref.Length, offset+MaxPayloadBytes)
		n, e := file.ReadAt(ctx, data[offset:end], int64(ref.Offset+offset))
		if e != nil && !errors.Is(e, io.EOF) || uint64(n) != end-offset {
			return nil, errors.Join(e, io.ErrUnexpectedEOF)
		}
		offset = end
	}
	return data, nil
}

// ExecuteXPath валидирует credit/handles до чтения и использует ComputeGate для
// CompileWithNS, validator, navigator и evaluate. output получает только draft
// LE Start/End/kind records; parent публикует их исключительно после Summary ACK.
func ExecuteXPath(ctx context.Context, request Frame, service *platform.IOService, gate platform.IOGate, output *JobOutput) (Frame, error) {
	compute, ok := gate.(search.ComputeGate)
	if ctx == nil || service == nil || !ok || output == nil || request.Header.Role != BulkRole {
		return Frame{}, ErrProtocol
	}
	var args XPathArgs
	if decodeReply(request.Payload, &args) != nil || args.MemoryBytes == 0 || args.BudgetNanos <= 0 || args.BudgetNanos != request.Header.RegexpBudgetNanos {
		return Frame{}, ErrProtocol
	}
	credit := matchCredit{limit: args.MemoryBytes}
	// Input/query bytes остаются живы после helper, поэтому их lifetime-кредит
	// резервируется на весь вызов, дополнительно к краткому transport буферу helper.
	if args.Input.Length > math.MaxUint64-args.Query.Length {
		return Frame{}, ErrProtocol
	}
	release, err := credit.reserve(ctx, args.Input.Length+args.Query.Length)
	if err != nil {
		return Frame{}, xpathServiceError{err}
	}
	defer release()
	input, err := loadXPathFile(ctx, service, args.Input, credit.reserve)
	if err != nil {
		return Frame{}, xpathServiceError{err}
	}
	query, err := loadXPathFile(ctx, service, args.Query, credit.reserve)
	if err != nil {
		return Frame{}, xpathServiceError{err}
	}
	if args.Query.Length > (math.MaxUint64-(256<<10))/64 {
		return Frame{}, ErrProtocol
	}
	queryRelease, err := credit.reserve(ctx, args.Query.Length*64+256<<10)
	if err != nil {
		return Frame{}, xpathServiceError{err}
	}
	defer queryRelease()
	var parsed structured.XPathRequest
	decoder := json.NewDecoder(bytes.NewReader(query))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&parsed) != nil || decoder.Decode(new(any)) != io.EOF {
		return Frame{}, xpathServiceError{structured.ErrXPath}
	}
	file, err := service.WritableCacheFile(args.Output.Handle)
	if err != nil {
		return Frame{}, err
	}
	size, err := file.Size(ctx)
	if err != nil || size != 0 || args.Output.Offset != 0 || args.Output.Length != 0 {
		return Frame{}, ErrProtocol
	}
	batch := make([]byte, 0, 64<<10)
	offset := uint64(0)
	write := func(data []byte) error {
		if offset > math.MaxInt64 || uint64(len(data)) > math.MaxInt64-offset {
			return structured.ErrTreeResource
		}
		n, e := file.WriteAt(ctx, data, int64(offset))
		if e != nil {
			return e
		}
		if n != len(data) {
			return io.ErrShortWrite
		}
		offset += uint64(n)
		return nil
	}
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := write(batch); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}
	summary, err := structured.RunXPathWithCompute(ctx, input, parsed, credit.reserve, compute.RunRegexp, func(hit structured.XPathHit) error {
		var row [24]byte
		binary.LittleEndian.PutUint64(row[:], hit.Start)
		binary.LittleEndian.PutUint64(row[8:], hit.End)
		kind := uint64(1)
		switch hit.Kind {
		case "attribute":
			kind = 2
		case "text":
			kind = 3
		case "comment":
			kind = 4
		case "document":
			kind = 5
		}
		binary.LittleEndian.PutUint64(row[16:], kind)
		batch = append(batch, row[:]...)
		if len(batch) >= 64<<10-24 {
			return flush()
		}
		return nil
	})
	if err != nil {
		return Frame{}, xpathServiceError{err}
	}
	if err = flush(); err != nil {
		return Frame{}, err
	}
	scalar := summary.Scalar
	summary.Scalar = ""
	for start := 0; start < len(scalar); {
		end := min(len(scalar), start+64<<10)
		if err = write([]byte(scalar[start:end])); err != nil {
			return Frame{}, err
		}
		start = end
	}
	if err = file.Sync(ctx); err != nil {
		return Frame{}, err
	}
	payload, err := json.Marshal(struct {
		structured.XPathSummary
		ScalarBytes uint64
	}{summary, uint64(len(scalar))})
	return Frame{Payload: payload}, err
}

// RunRemoteXPath закрепляет оба файла до terminal ACK и дренирует draft при cancel.
// ctx ограничивает I/O, input/query — Bulk capabilities, memory — admission parent,
// budget — deadline каждого compute вызова, collect — consumer draft frames.
// Возвращает Summary/ошибку; при failure все собранные кадры нужно отбросить.
func RunRemoteXPath(ctx context.Context, input, query, output *RemoteFile, memory uint64, budget time.Duration, collect func(Frame) error) (CallResult, error) {
	if input == nil || query == nil || output == nil || budget <= 0 {
		return CallResult{}, ErrProtocol
	}
	unlock, err := lockXPathFiles(input, query, output)
	if err != nil {
		return CallResult{}, err
	}
	defer unlock()
	// Размеры получают до pair lock: вызывающий передаёт их через reference snapshots
	// после Sync. Здесь прямой metadata запрос под тем же pair lock не реентерабелен.
	ref := input.reference
	qref := query.reference
	args := XPathArgs{Input: PatternReference{Handle: ref.handle}, Query: PatternReference{Handle: qref.handle}, Output: PatternReference{Handle: output.reference.handle}, MemoryBytes: memory, BudgetNanos: int64(budget)}
	// remoteReference.call использует уже удерживаемый owner mutex, а не f.Size.
	size, err := ref.call(ctx, platform.SizeCommand, nil, 0, 0)
	if err != nil {
		return CallResult{}, err
	}
	var inputCount struct{ Bytes uint64 }
	if decodeReply(size.Frame.Payload, &inputCount) != nil {
		return CallResult{}, ErrProtocol
	}
	size, err = qref.call(ctx, platform.SizeCommand, nil, 0, 0)
	if err != nil {
		return CallResult{}, err
	}
	var queryCount struct{ Bytes uint64 }
	if decodeReply(size.Frame.Payload, &queryCount) != nil {
		return CallResult{}, ErrProtocol
	}
	args.Input.Length = inputCount.Bytes
	args.Query.Length = queryCount.Bytes
	payload, err := json.Marshal(args)
	if err != nil {
		return CallResult{}, err
	}
	id, err := operationID(ctx)
	if err != nil {
		return CallResult{}, err
	}
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ticket, err := ref.pool.SubmitTo(callCtx, ref.worker, ref.generation, ref.resources, Frame{Header: Header{Kind: StartMessage, OperationID: id, Command: XPathCommand, RegexpBudgetNanos: int64(budget)}, Payload: payload})
	if err != nil {
		return CallResult{}, err
	}
	var collectErr error
	for frame := range ticket.Future.Events() {
		if collectErr == nil && collect != nil {
			collectErr = collect(frame)
			if collectErr != nil {
				cancel()
			}
		}
	}
	answer := <-ticket.Future.Result()
	return answer, errors.Join(answer.Err, collectErr)
}

// lockXPathFiles упорядочивает locks трёх capabilities одного Bulk поколения.
func lockXPathFiles(files ...*RemoteFile) (func(), error) {
	refs := make([]*remoteReference, 0, len(files))
	for _, file := range files {
		if file == nil || file.reference == nil {
			return nil, ErrProtocol
		}
		refs = append(refs, file.reference)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].handle < refs[j].handle })
	for i, ref := range refs {
		if i > 0 && ref == refs[i-1] {
			return nil, ErrProtocol
		}
	}
	for _, ref := range refs {
		ref.mu.Lock()
	}
	unlock := func() {
		for i := len(refs) - 1; i >= 0; i-- {
			refs[i].mu.Unlock()
		}
	}
	for _, ref := range refs {
		if ref.worker != 1 || ref.pool != refs[0].pool || ref.generation != refs[0].generation || ref.closed || ref.closeAttempted || ref.pool.ownerExited(ref.worker, ref.generation) {
			unlock()
			return nil, platform.ErrClosed
		}
	}
	return unlock, nil
}
