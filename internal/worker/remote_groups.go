package worker

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"strings"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/search"
)

// GroupNames получает все имена captures из изолированного regexp worker.
// ctx задаёт отмену; возвращает owned []string и release его допуска. Caller
// вызывает release после разбора replacement/окончания использования имён.
// Большое имя передаётся порциями; ошибка отбрасывает весь draft. При IOStalled
// credit физического owner сохраняется pool до подтверждённого Wait.
func (m *RemoteMatcher) GroupNames(ctx context.Context) ([]string, func(), error) {
	if m == nil || ctx == nil || m.plan.Groups == 0 || m.plan.Groups > math.MaxInt {
		return nil, nil, search.ErrInvalid
	}
	patternBytes := uint64(len(m.request.Pattern))
	workerBytes, err := matchSum(2*patternBytes, m.plan.ParseBytes, m.plan.ProgramBytes, 2*MaxPayloadBytes)
	if err != nil {
		return nil, nil, err
	}
	parentBytes, err := matchSum(2*patternBytes, m.plan.Groups*32, 2*MaxPayloadBytes, 65536)
	if err != nil {
		return nil, nil, err
	}
	peak, err := matchSum(workerBytes, parentBytes)
	if err != nil {
		return nil, nil, err
	}
	release, err := m.admit(ctx, peak)
	if err != nil {
		return nil, nil, err
	}
	if release == nil {
		return nil, nil, search.ErrInvalid
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	unlock, err := m.lock()
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	request, pattern := m.wire()
	payload, err := json.Marshal(PlanMatchArgs{Request: request, PatternFile: pattern, MemoryBytes: workerBytes})
	if err != nil || len(payload) > MaxPayloadBytes {
		return nil, nil, search.ErrResource
	}
	names := make([]string, int(m.plan.Groups))
	var group, offset, total, sum uint64
	var name strings.Builder
	result, err := m.call(ctx, MatchGroupsCommand, payload, func(frame Frame) error {
		if frame.Header.Kind != CommitBatchMessage || len(frame.Payload) < 24 || len(frame.Payload) > 24+(64<<10) {
			return ErrProtocol
		}
		data := frame.Payload
		id, size, first := binary.LittleEndian.Uint64(data), binary.LittleEndian.Uint64(data[8:]), binary.LittleEndian.Uint64(data[16:])
		chunk := data[24:]
		if id != group || group >= uint64(len(names)) || first != offset || size > patternBytes || !utf8.Valid(chunk) {
			return ErrProtocol
		}
		if offset == 0 {
			if size > patternBytes-sum {
				return ErrProtocol
			}
			total = size
			sum += size
			name.Grow(int(size))
		}
		if size != total || offset > total || uint64(len(chunk)) > total-offset || len(chunk) == 0 && total != 0 {
			return ErrProtocol
		}
		_, _ = name.Write(chunk)
		offset += uint64(len(chunk))
		if offset == total {
			names[group] = name.String()
			name = strings.Builder{}
			group++
			offset = 0
		}
		return nil
	})
	if result.IO.Phase == StalledPhase {
		m.line.reference.pool.retainAdmission(m.line.reference.worker, m.line.reference.generation, release)
		release = nil
	}
	if err != nil {
		return nil, nil, err
	}
	var summary matchGroupsSummary
	if decodeReply(result.Frame.Payload, &summary) != nil || summary.Groups != m.plan.Groups || summary.PatternSHA256 != m.plan.PatternSHA256 || group != m.plan.Groups || offset != 0 || names[0] != "" {
		return nil, nil, ErrProtocol
	}
	ownedRelease := release
	release = nil
	return names, ownedRelease, nil
}
