package worker

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// MatchGroupsCommand возвращает имена regexp групп порциями после isolated compile.
const MatchGroupsCommand = "MatchGroups"

// matchGroupsSummary подтверждает все draft имена только terminal ответом.
type matchGroupsSummary struct {
	Groups        uint64
	PatternSHA256 [32]byte
}

// MatchGroups компилирует PlanMatchArgs в worker под gate и выдаёт output имена
// в CommitBatch [group,total,offset uint64 LE; bytes≤64 КиБ]. ctx ограничивает
// операции, request/service/gate заимствуются. Возвращает terminal hash/count
// либо ошибку; draft не разрешает mutation документа и не раскрывает текст ошибки.
func MatchGroups(ctx context.Context, request Frame, service *platform.IOService, gate platform.IOGate, output *JobOutput) (Frame, error) {
	compute, ok := gate.(search.ComputeGate)
	if ctx == nil || service == nil || output == nil || !ok || request.Header.Role != BulkRole {
		return Frame{}, ErrProtocol
	}
	var args PlanMatchArgs
	if decodeReply(request.Payload, &args) != nil || args.MemoryBytes == 0 || int64(args.Request.CallBudget()) != request.Header.RegexpBudgetNanos {
		return Frame{}, ErrProtocol
	}
	credit := matchCredit{limit: args.MemoryBytes}
	loaded, release, err := loadMatchPattern(ctx, service, args.Request, args.PatternFile, credit.reserve)
	if err != nil {
		return Frame{}, matchLineError{err}
	}
	defer release()
	var matcher *search.Matcher
	err = compute.RunRegexp(ctx, func() error { var err error; matcher, err = search.NewMatcher(ctx, loaded, credit.reserve); return err })
	if err != nil {
		return Frame{}, matchLineError{err}
	}
	defer matcher.Close()
	summary := matchGroupsSummary{PatternSHA256: sha256.Sum256([]byte(loaded.Pattern))}
	err = matcher.GroupNames(ctx, func(id uint64, name string) error {
		if id != summary.Groups {
			return ErrProtocol
		}
		summary.Groups++
		for offset := 0; ; {
			end := min(len(name), offset+(64<<10))
			for end < len(name) && !utf8.RuneStart(name[end]) {
				end--
			}
			data := make([]byte, 24, end-offset+24)
			binary.LittleEndian.PutUint64(data, id)
			binary.LittleEndian.PutUint64(data[8:], uint64(len(name)))
			binary.LittleEndian.PutUint64(data[16:], uint64(offset))
			data = append(data, name[offset:end]...)
			if err := output.Emit(CommitBatchMessage, data); err != nil {
				return err
			}
			offset = end
			if offset == len(name) {
				return nil
			}
		}
	})
	if err != nil {
		return Frame{}, matchLineError{err}
	}
	data, err := json.Marshal(summary)
	return Frame{Payload: data}, err
}
