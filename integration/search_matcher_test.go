//go:build integration

package integration_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// matcherWorkerHarness владеет одним реальным Bulk worker и его запросами.
type matcherWorkerHarness struct {
	supervisor *worker.Supervisor
	next       uint64
}

// newMatcherWorker создаёт изолированный worker и подтверждает его остановку cleanup.
func newMatcherWorker(t *testing.T) *matcherWorkerHarness {
	t.Helper()
	factory, err := worker.ExecFactory(os.Getenv("UNIEDIT_TEST_WORKER"), worker.BulkRole)
	if err != nil {
		t.Fatal(err)
	}
	supervisor, err := worker.NewSupervisor(worker.BulkRole, factory, worker.DefaultIOPolicy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		supervisor.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := supervisor.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	return &matcherWorkerHarness{supervisor: supervisor}
}

// call дренирует все ограниченные draft кадры до терминального ответа.
func (h *matcherWorkerHarness) call(ctx context.Context, command string, handle uint64, payload []byte, budget time.Duration, emit func(worker.Frame)) worker.CallResult {
	h.next++
	future, err := h.supervisor.Submit(ctx, worker.Frame{Header: worker.Header{Kind: worker.StartMessage, Role: worker.BulkRole, OperationID: 1, RequestID: h.next, Command: command, Handle: handle, RegexpBudgetNanos: int64(budget)}, Payload: payload})
	if err != nil {
		return worker.CallResult{Err: err}
	}
	for frame := range future.Events() {
		if emit != nil {
			emit(frame)
		}
	}
	return <-future.Result()
}

// open закрепляет synthetic UTF-8 файл, не создавая больших входных IPC payload.
func (h *matcherWorkerHarness) open(t *testing.T, text string) uint64 {
	t.Helper()
	path := filepath.Join(t.TempDir(), "line.txt")
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(platform.OpenRootArgs{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	result := h.call(t.Context(), string(platform.OpenSourceCommand), 0, payload, 0, nil)
	if result.Err != nil || result.Frame.Header.Handle == 0 {
		t.Fatal(result.Err)
	}
	return result.Frame.Header.Handle
}

// match исполняет одно regexp сопоставление с выбранным вычислительным бюджетом.
func (h *matcherWorkerHarness) match(ctx context.Context, handle uint64, pattern string, length, memory uint64, budget time.Duration, emit func(worker.Frame)) worker.CallResult {
	args := worker.MatchLineArgs{Request: search.SearchRequest{Pattern: pattern, Regexp: true, CaseSensitive: true, RegexpCallBudget: budget}, Length: length, MemoryBytes: memory}
	payload, err := json.Marshal(args)
	if err != nil {
		return worker.CallResult{Err: err}
	}
	return h.call(ctx, worker.MatchLineCommand, handle, payload, budget, emit)
}

// TestRegexpWorkerCapturesAndAdmission проверяет реальный IPC, полный набор
// >65536 captures и отказ по RAM без ошибочного Completed/усечения строки.
func TestRegexpWorkerCapturesAndAdmission(t *testing.T) {
	h := newMatcherWorker(t)
	const count = 70001
	handle := h.open(t, strings.Repeat("я", count))
	groups := uint64(0)
	result := h.match(t.Context(), handle, `(?P<letter>я)(x)?`, 2*count, 128<<20, 5*time.Second, func(frame worker.Frame) {
		if frame.Header.Kind != worker.CommitBatchMessage || len(frame.Payload)%32 != 0 {
			t.Fatal("неверный frame", frame.Header.Kind)
		}
		for data := frame.Payload; len(data) > 0; data = data[32:] {
			ordinal := binary.LittleEndian.Uint64(data)
			group := binary.LittleEndian.Uint64(data[8:])
			start, end := int64(binary.LittleEndian.Uint64(data[16:])), int64(binary.LittleEndian.Uint64(data[24:]))
			if ordinal != groups/3 || group != groups%3 || group == 2 && (start != -1 || end != -1) || group < 2 && (start != int64(2*ordinal) || end != int64(2*ordinal+2)) {
				t.Fatal(groups, ordinal, group, start, end)
			}
			groups++
		}
	})
	var summary worker.MatchLineSummary
	if result.Err != nil || json.Unmarshal(result.Frame.Payload, &summary) != nil || summary.Matches != count || summary.Groups != 3 || groups != 3*count {
		t.Fatal(summary, groups, result.Err)
	}
	result = h.match(t.Context(), handle, `я`, 2*count, 32, 5*time.Second, func(worker.Frame) { t.Fatal("draft при отказе допуска") })
	var remote *worker.RemoteError
	if !errors.As(result.Err, &remote) || remote.Code != "NoMemory" {
		t.Fatal(result.Err)
	}
}

// TestRegexpRealWorkerTimeLimitAndRetry подтверждает Kill/Wait, настраиваемый
// срок одного вызова и повтор той же строки после настоящего выхода владельца.
func TestRegexpRealWorkerTimeLimitAndRetry(t *testing.T) {
	const size = 8192
	t.Run("TimeLimit", func(t *testing.T) {
		h := newMatcherWorker(t)
		handle := h.open(t, strings.Repeat("A", size))
		start := time.Now()
		result := h.match(t.Context(), handle, `.*[^A-Z]|[A-Z]`, size, 128<<20, 20*time.Millisecond, func(worker.Frame) { t.Fatal("неподтверждённая строка") })
		elapsed := time.Since(start)
		if result.IO.Outcome != "TimeLimit" || result.IO.Phase != worker.ExitedPhase || elapsed > time.Second {
			t.Fatal(result.Err, result.IO, elapsed)
		}
		t.Logf("REGEXP_TIMELIMIT budget_ms=20 stopped_ms=%.3f wait_confirmed=%t", float64(elapsed)/float64(time.Millisecond), result.IO.Phase == worker.ExitedPhase)
	})
	t.Run("RetryLargerBudget", func(t *testing.T) {
		h := newMatcherWorker(t)
		handle := h.open(t, strings.Repeat("A", size))
		result := h.match(t.Context(), handle, `.*[^A-Z]|[A-Z]`, size, 128<<20, 10*time.Second, nil)
		var summary worker.MatchLineSummary
		if result.Err != nil || json.Unmarshal(result.Frame.Payload, &summary) != nil || summary.Matches != size {
			t.Fatal(summary, result.Err, result.IO)
		}
	})
}

// TestRegexpRealWorkerCancel подтверждает отмену непрерываемого stdlib вызова
// отдельным процессом, не оставляя работающую regexp-горутину в контроллере.
func TestRegexpRealWorkerCancel(t *testing.T) {
	h := newMatcherWorker(t)
	handle := h.open(t, strings.Repeat("A", 32768))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan worker.CallResult, 1)
	go func() { done <- h.match(ctx, handle, `.*[^A-Z]|[A-Z]`, 32768, 128<<20, time.Minute, nil) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		state := h.supervisor.Snapshot()
		if state.IO.Active && state.IO.Kind == "Regexp" && state.IO.StepID > 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker не вошёл в regexp", state)
		}
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	cancel()
	result := <-done
	if result.IO.Phase != worker.ExitedPhase || time.Since(start) > time.Second || result.Err == nil {
		t.Fatal(result.Err, result.IO, time.Since(start))
	}
}
