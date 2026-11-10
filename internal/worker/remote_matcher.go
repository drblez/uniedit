package worker

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"math"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// RemoteMatcher выполняет один regexp-вызов за раз в Bulk worker. Дескрипторы
// принадлежат вызывающему и должны оставаться открытыми до окончания Scan.
type RemoteMatcher struct {
	// line/pattern — файлы одного поколения Bulk; pattern может отсутствовать.
	line, pattern *RemoteFile
	// request содержит только семантику matcher, без большого списка документов.
	request search.SearchRequest
	// plan закреплён успешной проверкой worker; admit допускает совокупный peak.
	plan  search.RegexpPlan
	admit search.Admission
}

// NewRemoteMatcher проверяет request в Bulk worker, до начала обхода области.
// line содержит подготовленный UTF-8 текст. patternFile, если задан, содержит
// request.Pattern с offset 0 и остаётся неизменным; его размер проверяется worker.
// admit резервирует дополнительную память parent и worker одновременно. Возвращает
// matcher либо ошибку синтаксиса/ресурса/worker; файловыми owners не распоряжается.
func NewRemoteMatcher(ctx context.Context, request search.SearchRequest, line, patternFile *RemoteFile, admit search.Admission) (*RemoteMatcher, error) {
	if ctx == nil || line == nil || line.reference == nil || admit == nil || !request.Regexp || !utf8.ValidString(request.Pattern) || request.RegexpCallBudget < 0 || patternFile != nil && (patternFile.reference == nil || patternFile.reference == line.reference) {
		return nil, search.ErrInvalid
	}
	parse, err := search.RegexpParseBytes(uint64(len(request.Pattern)), !request.CaseSensitive)
	if err != nil {
		return nil, err
	}
	patternBytes := uint64(len(request.Pattern))
	credit, err := matchSum(parse, 2*patternBytes, 2*MaxPayloadBytes)
	if err != nil {
		return nil, err
	}
	release, err := admit(ctx, credit)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, search.ErrInvalid
	}
	// При IOStalled physical owner ещё может удерживать worker peak. В таком
	// исходе release передаётся pool, а не исполняется при возврате из RPC.
	defer func() {
		if release != nil {
			release()
		}
	}()
	m := &RemoteMatcher{line: line, pattern: patternFile, request: search.SearchRequest{Pattern: request.Pattern, Regexp: true, CaseSensitive: request.CaseSensitive, WholeWord: request.WholeWord, RegexpCallBudget: request.RegexpCallBudget}, admit: admit}
	unlock, err := m.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	wireRequest, pattern := m.wire()
	payload, err := json.Marshal(PlanMatchArgs{Request: wireRequest, PatternFile: pattern, MemoryBytes: credit})
	if err != nil || len(payload) > MaxPayloadBytes {
		// Большой образец передаётся через patternFile, а не усекается.
		return nil, search.ErrResource
	}
	result, err := m.call(ctx, PlanMatchCommand, payload, nil)
	if result.IO.Phase == StalledPhase {
		m.line.reference.pool.retainAdmission(m.line.reference.worker, m.line.reference.generation, release)
		release = nil
	}
	if err != nil {
		return nil, err
	}
	if err = decodeReply(result.Frame.Payload, &m.plan); err != nil || m.plan.PatternSHA256 != sha256.Sum256([]byte(request.Pattern)) || m.plan.Groups == 0 || m.plan.Groups > patternBytes+1 || m.plan.ParseBytes != parse || m.plan.ProgramBytes < 65536 {
		return nil, ErrProtocol
	}
	return m, nil
}

// Plan возвращает численный план, полученный успешной проверкой worker.
// Возвращаемое значение независимо от последующих вызовов Scan.
func (m *RemoteMatcher) Plan() search.RegexpPlan { return m.plan }

// Scan сопоставляет полный UTF-8 диапазон offset/length файла line. emit получает
// заимствованные captures только после успешного терминального ответа worker.
// ctx отменяет worker через supervisor; ошибка не вызывает emit для draft строки.
// Диапазоны не ограничиваются количеством: допускается их полный верхний peak
// либо весь вызов отвергается до первой аллокации и запуска worker.
func (m *RemoteMatcher) Scan(ctx context.Context, offset, length uint64, emit func(search.LineMatch) error) error {
	if m == nil || ctx == nil || emit == nil || length > uint64(math.MaxInt) || offset > math.MaxInt64 || length > math.MaxInt64-offset {
		return search.ErrInvalid
	}
	groups := m.plan.Groups
	if groups > (math.MaxUint64-48)/32 || length == math.MaxUint64 || length+1 > (math.MaxUint64-65536)/(48+groups*32) {
		return search.ErrResource
	}
	findBytes := (length+1)*(48+groups*32) + 65536
	// findBytes уже покрывает captures; произведение ниже не переполняется.
	parentBytes := (length + 1) * groups * 32
	if parentBytes > uint64(math.MaxInt) {
		return search.ErrResource
	}
	workerBytes, err := matchSum(length, 2*uint64(len(m.request.Pattern)), 2*MaxPayloadBytes, m.plan.ProgramBytes, max(m.plan.ParseBytes, findBytes))
	if err != nil {
		return err
	}
	peak, err := matchSum(workerBytes, parentBytes, groups*16, 2*MaxPayloadBytes)
	if err != nil {
		return err
	}
	release, err := m.admit(ctx, peak)
	if err != nil {
		return err
	}
	if release == nil {
		return search.ErrInvalid
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	wireRequest, pattern := m.wire()
	payload, err := json.Marshal(MatchLineArgs{Request: wireRequest, PatternFile: pattern, Offset: offset, Length: length, MemoryBytes: workerBytes})
	if err != nil || len(payload) > MaxPayloadBytes {
		unlock()
		return search.ErrResource
	}
	data := make([]byte, 0, int(parentBytes))
	result, err := m.call(ctx, MatchLineCommand, payload, func(frame Frame) error {
		if frame.Header.Kind != CommitBatchMessage || len(frame.Payload)%32 != 0 || len(frame.Payload) > cap(data)-len(data) {
			return ErrProtocol
		}
		data = append(data, frame.Payload...)
		return nil
	})
	if result.IO.Phase == StalledPhase {
		m.line.reference.pool.retainAdmission(m.line.reference.worker, m.line.reference.generation, release)
		release = nil
	}
	// emit может писать payload через тот же Bulk worker: owner завершён,
	// reference lock снят до callback, иначе получился бы взаимный deadlock.
	unlock()
	if err != nil {
		return err
	}
	var summary MatchLineSummary
	if decodeReply(result.Frame.Payload, &summary) != nil || summary.Matches > length+1 || summary.Groups != groups && summary.Matches != 0 || summary.Matches*groups*32 != uint64(len(data)) {
		return ErrProtocol
	}
	// Весь draft проверяется до первого emit: даже повреждённый последний кадр
	// не должен начать публикацию строки. Сами payload bytes не копируются повторно.
	for i := uint64(0); i < uint64(len(data))/32; i++ {
		part := data[i*32:]
		start, end := int64(binary.LittleEndian.Uint64(part[16:])), int64(binary.LittleEndian.Uint64(part[24:]))
		if binary.LittleEndian.Uint64(part) != i/groups || binary.LittleEndian.Uint64(part[8:]) != i%groups || start < -1 || end < start || start == -1 && end != -1 || end > int64(length) || i%groups == 0 && start < 0 {
			return ErrProtocol
		}
	}
	captures := make([]search.Capture, int(groups))
	for ordinal := uint64(0); ordinal < summary.Matches; ordinal++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for group := range captures {
			part := data[(ordinal*groups+uint64(group))*32:]
			captures[group] = search.Capture{Start: int(int64(binary.LittleEndian.Uint64(part[16:]))), End: int(int64(binary.LittleEndian.Uint64(part[24:])))}
		}
		if err := emit(search.LineMatch{Match: search.Match{Start: uint64(captures[0].Start), End: uint64(captures[0].End)}, Captures: captures}); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// matchSum проверяет сумму резервов до аллокаций.
func matchSum(values ...uint64) (uint64, error) {
	total := uint64(0)
	for _, n := range values {
		if n > math.MaxUint64-total {
			return 0, search.ErrResource
		}
		total += n
	}
	return total, nil
}

// wire заменяет большой inline образец проверенным file ref.
func (m *RemoteMatcher) wire() (search.SearchRequest, *PatternReference) {
	request := m.request
	if m.pattern == nil {
		return request, nil
	}
	request.Pattern = ""
	return request, &PatternReference{Handle: m.pattern.reference.handle, Length: uint64(len(m.request.Pattern))}
}

// lock фиксирует refs в порядке handle, исключая Close до терминального ответа.
func (m *RemoteMatcher) lock() (func(), error) {
	a := m.line.reference
	b := a
	if m.pattern != nil {
		b = m.pattern.reference
	}
	if a.handle > b.handle {
		a, b = b, a
	}
	a.mu.Lock()
	if b != a {
		b.mu.Lock()
	}
	unlock := func() {
		if b != a {
			b.mu.Unlock()
		}
		a.mu.Unlock()
	}
	if a.worker != 1 || b.worker != 1 || a.pool != b.pool || a.generation != b.generation || a.closed || a.closeAttempted || b.closed || b.closeAttempted || a.pool.ownerExited(a.worker, a.generation) {
		unlock()
		return nil, platform.ErrClosed
	}
	return unlock, nil
}

// call дренирует draft даже при ошибке; терминальный ответ подтверждает окончание
// использования допущенной памяти. Отмена не оставляет regexp в parent goroutine.
func (m *RemoteMatcher) call(ctx context.Context, command string, payload []byte, collect func(Frame) error) (CallResult, error) {
	id, err := operationID(ctx)
	if err != nil {
		return CallResult{}, err
	}
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ref := m.line.reference
	ticket, err := ref.pool.SubmitTo(callCtx, ref.worker, ref.generation, ref.resources, Frame{Header: Header{Kind: StartMessage, OperationID: id, Command: command, Handle: ref.handle, RegexpBudgetNanos: int64(m.request.CallBudget())}, Payload: payload})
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
	result := <-ticket.Future.Result()
	if result.Err != nil {
		return result, result.Err
	}
	return result, collectErr
}
