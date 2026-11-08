// Package diagnostics хранит ограниченную локальную диагностику без текста документов.
package diagnostics

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"runtime"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	ErrInvalidEvent = errors.New("недопустимое диагностическое событие")
	ErrBusy         = errors.New("диагностическая запись уже выполняется")
)

type StackFrame struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// Trace создаётся только из runtime.Callers: текст документа не может стать стеком.
type Trace struct{ frames []StackFrame }

func bounded(value string, maximum int) string {
	if len(value) <= maximum {
		return value
	}
	for maximum > 0 && !utf8.RuneStart(value[maximum]) {
		maximum--
	}
	return value[:maximum]
}

func CaptureTrace(skip int) Trace {
	if skip < 0 || skip > 16 {
		skip = 0
	}
	var pcs [32]uintptr
	n := runtime.Callers(skip+2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	trace := Trace{}
	for {
		frame, more := frames.Next()
		if frame.Function != "" {
			trace.frames = append(trace.frames, StackFrame{Function: bounded(frame.Function, 256),
				File: bounded(filepath.Base(frame.File), 128), Line: frame.Line})
		}
		if !more {
			return trace
		}
	}
}

func (trace Trace) Frames() []StackFrame { return append([]StackFrame(nil), trace.frames...) }

func (trace Trace) MarshalJSON() ([]byte, error) { return json.Marshal(trace.frames) }

func validKind(kind string) bool {
	switch kind {
	case "Open", "Search", "Filter", "Export", "Edit", "Save", "Format", "Shutdown", "Index", "Highlight", "Diagnostics", "FileIO", "Session", "Recovery":
		return true
	default:
		return false
	}
}

func validOutcome(outcome string) bool {
	switch outcome {
	case "Queued", "Running", "Completed", "Cancelled", "Incomplete", "Failed", "IOStalled":
		return true
	default:
		return false
	}
}

func validCode(code string) bool {
	switch code {
	case "", "InternalFailure", "ResourceFailure", "IOStalled", "RecoveryRequired", "TimeLimit", "PanicFailure":
		return true
	default:
		return false
	}
}

// SafeFault — контракт потребителя диагностики; обычный Error() не журналируется.
type SafeFault interface {
	DiagnosticCode() string
	DiagnosticTrace() Trace
}

func FromError(err error) (string, Trace) {
	if err == nil {
		return "", Trace{}
	}
	code := "InternalFailure"
	trace := Trace{}
	pending := []error{err}
	for visited := 0; visited < 32 && len(pending) > 0; visited++ {
		current := pending[0]
		pending = pending[1:]
		if current == nil {
			continue
		}
		if safe, ok := current.(SafeFault); ok {
			candidate := safe.DiagnosticCode()
			if validCode(candidate) && candidate != "" && (code == "InternalFailure" || candidate == "PanicFailure") {
				code = candidate
			}
			if len(trace.frames) == 0 {
				trace = safe.DiagnosticTrace()
			}
		}
		switch cause := current.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range cause.Unwrap() {
				if len(pending) >= 32-visited {
					break
				}
				pending = append(pending, child)
			}
		case interface{ Unwrap() error }:
			pending = append(pending, cause.Unwrap())
		}
	}
	return code, trace
}

type Event struct {
	Sequence      uint64        `json:"sequence"`
	OperationID   uint64        `json:"operation_id"`
	StepID        uint64        `json:"step_id,omitempty"`
	Kind          string        `json:"kind"`
	Outcome       string        `json:"outcome"`
	Code          string        `json:"code,omitempty"`
	Duration      time.Duration `json:"duration_ns"`
	WorkBytes     uint64        `json:"work_bytes"`
	Role          string        `json:"role,omitempty"`
	QueueDepth    int           `json:"queue_depth,omitempty"`
	QueueCapacity int           `json:"queue_capacity,omitempty"`
	PoolBusy      int           `json:"pool_busy,omitempty"`
	PoolCapacity  int           `json:"pool_capacity,omitempty"`
	Trace         Trace         `json:"trace"`
}

func (event Event) Validate() error {
	if event.OperationID == 0 || !validKind(event.Kind) || !validOutcome(event.Outcome) || !validCode(event.Code) || event.Duration < 0 {
		return ErrInvalidEvent
	}
	if event.QueueDepth < 0 || event.QueueCapacity < 0 || event.QueueCapacity > 4 || event.QueueDepth > event.QueueCapacity ||
		event.PoolBusy < 0 || event.PoolCapacity < 0 || event.PoolBusy > event.PoolCapacity {
		return ErrInvalidEvent
	}
	maximum := 0
	switch event.Role {
	case "":
		if event.QueueDepth != 0 || event.QueueCapacity != 0 {
			return ErrInvalidEvent
		}
	case "Bulk", "State":
		maximum = 1
	case "Viewport":
		maximum = 2
	default:
		return ErrInvalidEvent
	}
	if event.PoolCapacity > maximum {
		return ErrInvalidEvent
	}
	return nil
}

type MetricKey struct{ Kind, Outcome, Code string }

type Metric struct {
	Operations uint64
	Errors     uint64
	Bytes      uint64
	DurationNS uint64
	Overflowed bool
}

func addMetric(value, delta uint64) (uint64, bool) {
	if delta > math.MaxUint64-value {
		return math.MaxUint64, true
	}
	return value + delta, false
}

type Journal struct {
	mu      sync.Mutex
	flushMu sync.Mutex
	events  []Event
	next    int
	count   int
	seq     uint64
	flushed uint64
	metrics map[MetricKey]Metric
}

func New(capacity int) (*Journal, error) {
	if capacity < 1 || capacity > 1024 {
		return nil, ErrInvalidEvent
	}
	return &Journal{events: make([]Event, capacity), metrics: make(map[MetricKey]Metric)}, nil
}

func (journal *Journal) Record(event Event) error {
	if err := event.Validate(); err != nil {
		return err
	}
	journal.mu.Lock()
	defer journal.mu.Unlock()
	if journal.seq == math.MaxUint64 {
		return ErrInvalidEvent
	}
	journal.seq++
	event.Sequence = journal.seq
	journal.events[journal.next] = event
	journal.next = (journal.next + 1) % len(journal.events)
	if journal.count < len(journal.events) {
		journal.count++
	}
	if event.Outcome != "Queued" && event.Outcome != "Running" {
		key := MetricKey{event.Kind, event.Outcome, event.Code}
		metric := journal.metrics[key]
		var overflow bool
		metric.Operations, overflow = addMetric(metric.Operations, 1)
		metric.Overflowed = metric.Overflowed || overflow
		metric.Bytes, overflow = addMetric(metric.Bytes, event.WorkBytes)
		metric.Overflowed = metric.Overflowed || overflow
		metric.DurationNS, overflow = addMetric(metric.DurationNS, uint64(event.Duration))
		metric.Overflowed = metric.Overflowed || overflow
		if event.Code != "" || event.Outcome == "Failed" || event.Outcome == "IOStalled" {
			metric.Errors, overflow = addMetric(metric.Errors, 1)
			metric.Overflowed = metric.Overflowed || overflow
		}
		journal.metrics[key] = metric
	}
	return nil
}

func (journal *Journal) Snapshot() []Event {
	journal.mu.Lock()
	defer journal.mu.Unlock()
	result := make([]Event, 0, journal.count)
	start := (journal.next - journal.count + len(journal.events)) % len(journal.events)
	for offset := 0; offset < journal.count; offset++ {
		result = append(result, journal.events[(start+offset)%len(journal.events)])
	}
	return result
}

func (journal *Journal) Metrics() map[MetricKey]Metric {
	journal.mu.Lock()
	defer journal.mu.Unlock()
	result := make(map[MetricKey]Metric, len(journal.metrics))
	for key, metric := range journal.metrics {
		result[key] = metric
	}
	return result
}

// Sink реализуется ограниченным I/O транспортом; журнал сам не открывает файлы.
type Sink interface {
	WriteEvent(context.Context, []byte) error
}

type sinkError struct{ cause error }

func (err sinkError) Error() string {
	return "не удалось записать локальную диагностику"
}
func (err sinkError) Unwrap() error { return err.cause }

func (journal *Journal) Flush(ctx context.Context, sink Sink) error {
	if ctx == nil || sink == nil {
		return ErrInvalidEvent
	}
	if !journal.flushMu.TryLock() {
		return ErrBusy
	}
	defer journal.flushMu.Unlock()
	for _, event := range journal.Snapshot() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if event.Sequence <= journal.flushed {
			continue
		}
		data, err := json.Marshal(event)
		if err != nil {
			return sinkError{err}
		}
		if err := sink.WriteEvent(ctx, append(data, '\n')); err != nil {
			return sinkError{err}
		}
		journal.flushed = event.Sequence
	}
	return nil
}
