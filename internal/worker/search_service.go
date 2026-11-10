package worker

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// MatchLineCommand выполняет поиск по подготовленному UTF-8 файлу в Bulk worker.
const MatchLineCommand = "MatchLine"

// PlanMatchCommand проверяет regexp в worker до первого чтения области поиска.
const PlanMatchCommand = "PlanMatch"

// PatternReference адресует UTF-8 образец в уже открытом файле того же worker.
// Это позволяет передавать образцы больше одного IPC кадра без продуктового лимита.
type PatternReference struct {
	// Handle/Offset/Length задают закреплённый диапазон; содержимое не меняется в вызове.
	Handle, Offset, Length uint64
}

// PlanMatchArgs задаёт проверку образца отдельно от поиска строки.
type PlanMatchArgs struct {
	// Request задаёт regexp и его настройки; PatternFile заменяет только Pattern.
	Request     search.SearchRequest
	PatternFile *PatternReference
	// MemoryBytes — заранее выданный parent резерв разбора, загрузки образца и IPC.
	MemoryBytes uint64
}

// MatchLineArgs задаёт один admitted вызов; входной файл уже закреплён handle.
// Длина строки не имеет продуктового максимума, но должна помещаться в MemoryBytes.
type MatchLineArgs struct {
	// Request содержит семантику matcher; область закреплена parent отдельно.
	Request search.SearchRequest
	// PatternFile заменяет inline Pattern диапазоном файла, если не равен nil.
	PatternFile *PatternReference
	// Offset/Length адресуют UTF-8 строку без EOL в файле handle.
	Offset, Length uint64
	// MemoryBytes — выданный parent кредит дополнительного RAM peak этого вызова.
	MemoryBytes uint64
}

// MatchLineSummary подтверждает полную строку только после успешного ответа.
type MatchLineSummary struct {
	// Matches — число совпадений, Groups включает основной диапазон с номером 0.
	Matches, Groups uint64
}

// matchCredit учитывает все одновременно удерживаемые допуски одного вызова.
type matchCredit struct{ limit, held uint64 }

// reserve отвергает нехватку до аллокации; release принадлежит одному owner.
func (c *matchCredit) reserve(ctx context.Context, bytes uint64) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if bytes > c.limit-c.held {
		return nil, search.ErrResource
	}
	c.held += bytes
	return func() { c.held -= bytes }, nil
}

// loadMatchPattern читает образец порциями под файловым gate после допуска
// двух копий (byte buffer и string). Вызывающий удерживает release до конца вызова.
func loadMatchPattern(ctx context.Context, service *platform.IOService, request search.SearchRequest, ref *PatternReference, admit search.Admission) (search.SearchRequest, func(), error) {
	if ref == nil {
		return request, func() {}, nil
	}
	if request.Pattern != "" || ref.Handle == 0 || ref.Length > uint64(math.MaxInt) || ref.Offset > math.MaxInt64 || ref.Length > math.MaxInt64-ref.Offset || ref.Length > math.MaxUint64/2 {
		return request, nil, ErrProtocol
	}
	release, err := admit(ctx, ref.Length*2)
	if err != nil {
		return request, nil, err
	}
	file, err := service.ProjectionFile(ref.Handle)
	if err != nil {
		release()
		return request, nil, err
	}
	size, err := file.Size(ctx)
	if err != nil || ref.Offset > size || ref.Length > size-ref.Offset {
		release()
		return request, nil, errors.Join(err, ErrProtocol)
	}
	data := make([]byte, int(ref.Length))
	for offset := uint64(0); offset < ref.Length; {
		end := min(ref.Length, offset+MaxPayloadBytes)
		n, err := file.ReadAt(ctx, data[offset:end], int64(ref.Offset+offset))
		if err != nil && !errors.Is(err, io.EOF) || n != int(end-offset) {
			release()
			return request, nil, errors.Join(err, io.ErrUnexpectedEOF)
		}
		offset = end
	}
	request.Pattern = string(data)
	return request, release, nil
}

// PlanMatch разбирает Args под ComputeGate и возвращает search.RegexpPlan.
// ctx/gate обеспечивают отдельный watchdog для непрерываемого syntax.Parse;
// ошибочный образец и NoMemory не выдают успешного плана и не раскрывают Pattern.
func PlanMatch(ctx context.Context, request Frame, service *platform.IOService, gate platform.IOGate) (Frame, error) {
	compute, ok := gate.(search.ComputeGate)
	if ctx == nil || service == nil || !ok || request.Header.Role != BulkRole {
		return Frame{}, ErrProtocol
	}
	var args PlanMatchArgs
	if err := decodeReply(request.Payload, &args); err != nil || args.MemoryBytes == 0 || int64(args.Request.CallBudget()) != request.Header.RegexpBudgetNanos {
		return Frame{}, ErrProtocol
	}
	credit := matchCredit{limit: args.MemoryBytes}
	loaded, release, err := loadMatchPattern(ctx, service, args.Request, args.PatternFile, credit.reserve)
	if err != nil {
		return Frame{}, matchLineError{err}
	}
	defer release()
	args.Request = loaded
	var plan search.RegexpPlan
	err = compute.RunRegexp(ctx, func() error {
		var err error
		plan, err = search.PlanRegexp(ctx, args.Request, credit.reserve)
		return err
	})
	if err != nil {
		return Frame{}, matchLineError{err}
	}
	payload, err := json.Marshal(plan)
	return Frame{Payload: payload}, err
}

// matchLineError переводит доменную причину в закрытый безопасный код IPC.
type matchLineError struct{ cause error }

// Error не раскрывает образец или путь подготовленного файла.
func (e matchLineError) Error() string { return "ошибка сопоставления строки" }

// Unwrap сохраняет исходную причину для локального обследования.
func (e matchLineError) Unwrap() error { return e.cause }

// WorkerErrorCode различает нехватку памяти, неверный вход и прочие отказы.
func (e matchLineError) WorkerErrorCode() string {
	if errors.Is(e.cause, search.ErrResource) {
		return "NoMemory"
	}
	if errors.Is(e.cause, search.ErrInvalid) {
		return "InvalidRequest"
	}
	return ""
}

// MatchLine читает request.Handle через service под файловым gate, затем
// исполняет matcher под тем же ComputeGate. ctx управляет отменой, output получает
// draft кадры captures по 32 байта: match ordinal, group ordinal, int64 start/end
// (little endian, -1 означает неучастие). Только успешный Frame с Summary разрешает
// Commit строки; при ошибке/TimeLimit все её draft кадры отбрасываются parent.
func MatchLine(ctx context.Context, request Frame, service *platform.IOService, gate platform.IOGate, output *JobOutput) (Frame, error) {
	if ctx == nil || service == nil || output == nil || request.Header.Role != BulkRole {
		return Frame{}, ErrProtocol
	}
	compute, ok := gate.(search.ComputeGate)
	if !ok {
		return Frame{}, ErrProtocol
	}
	var args MatchLineArgs
	if err := decodeReply(request.Payload, &args); err != nil || args.MemoryBytes == 0 || args.Length > uint64(math.MaxInt) || args.Offset > math.MaxInt64 || args.Length > math.MaxInt64-args.Offset || int64(args.Request.CallBudget()) != request.Header.RegexpBudgetNanos {
		return Frame{}, ErrProtocol
	}
	file, err := service.ProjectionFile(request.Header.Handle)
	if err != nil {
		return Frame{}, err
	}
	size, err := file.Size(ctx)
	if err != nil {
		return Frame{}, err
	}
	if args.Offset > size || args.Length > size-args.Offset {
		return Frame{}, ErrProtocol
	}
	credit := matchCredit{limit: args.MemoryBytes}
	loaded, patternRelease, err := loadMatchPattern(ctx, service, args.Request, args.PatternFile, credit.reserve)
	if err != nil {
		return Frame{}, matchLineError{err}
	}
	defer patternRelease()
	args.Request = loaded
	admit := credit.reserve
	// Текст, кадр выдачи и буфер IPC чтения допущены до первой аллокации.
	if args.Length > math.MaxUint64-2*MaxPayloadBytes {
		return Frame{}, matchLineError{search.ErrResource}
	}
	release, err := admit(ctx, args.Length+2*MaxPayloadBytes)
	if err != nil {
		return Frame{}, matchLineError{err}
	}
	defer release()
	text := make([]byte, int(args.Length))
	for offset := uint64(0); offset < args.Length; {
		end := min(args.Length, offset+MaxPayloadBytes)
		n, err := file.ReadAt(ctx, text[offset:end], int64(args.Offset+offset))
		if err != nil && !errors.Is(err, io.EOF) || n != int(end-offset) {
			return Frame{}, errors.Join(err, io.ErrUnexpectedEOF)
		}
		offset = end
	}
	var matcher *search.Matcher
	// Компиляция тоже непрерываема в stdlib; watchdog охватывает её отдельно.
	err = compute.RunRegexp(ctx, func() error {
		var err error
		matcher, err = search.NewMatcher(ctx, args.Request, admit)
		return err
	})
	if err != nil {
		return Frame{}, matchLineError{err}
	}
	defer matcher.Close()
	batch := make([]byte, 0, MaxPayloadBytes)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := output.Emit(CommitBatchMessage, batch); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}
	summary := MatchLineSummary{}
	err = matcher.ScanLine(ctx, text, compute, func(match search.LineMatch) error {
		if summary.Groups == 0 {
			summary.Groups = uint64(len(match.Captures))
		} else if summary.Groups != uint64(len(match.Captures)) {
			return ErrProtocol
		}
		for group, capture := range match.Captures {
			if len(batch)+32 > cap(batch) {
				if err := flush(); err != nil {
					return err
				}
			}
			batch = binary.LittleEndian.AppendUint64(batch, summary.Matches)
			batch = binary.LittleEndian.AppendUint64(batch, uint64(group))
			batch = binary.LittleEndian.AppendUint64(batch, uint64(int64(capture.Start)))
			batch = binary.LittleEndian.AppendUint64(batch, uint64(int64(capture.End)))
		}
		if summary.Matches == math.MaxUint64 {
			return ErrBudgetOverflow
		}
		summary.Matches++
		return nil
	})
	if err != nil {
		return Frame{}, matchLineError{err}
	}
	if err = flush(); err != nil {
		return Frame{}, err
	}
	payload, err := json.Marshal(summary)
	return Frame{Payload: payload}, err
}
