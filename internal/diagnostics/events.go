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

// Ошибки схемы события и конкурентного Flush; не содержат пользовательских данных.
var (
	// ErrInvalidEvent означает неверный enum/диапазон/обязательный параметр.
	ErrInvalidEvent = errors.New("недопустимое диагностическое событие")
	// ErrBusy запрещает второй параллельный Flush того же Journal.
	ErrBusy = errors.New("диагностическая запись уже выполняется")
)

// StackFrame содержит доверенное имя функции, basename файла и строку runtime
// стека; аргументы и абсолютные пути исключены CaptureTrace.
type StackFrame struct {
	// Function — имя runtime функции, максимум 256 UTF-8 байтов.
	Function string `json:"function"`
	// File — только basename исходного файла, максимум 128 UTF-8 байтов.
	File string `json:"file"`
	// Line — номер строки runtime кадра, без содержимого исходника.
	Line int `json:"line"`
}

// Trace создаётся только из runtime.Callers: текст документа не может стать стеком.
type Trace struct{ frames []StackFrame }

// bounded обрезает доверенное имя кадра до maximum байтов по границе UTF-8.
func bounded(value string, maximum int) string {
	if len(value) <= maximum {
		return value
	}
	for maximum > 0 && !utf8.RuneStart(value[maximum]) {
		maximum--
	}
	return value[:maximum]
}

// CaptureTrace захватывает до 32 runtime кадров, пропуская skip вызывающих
// функций сверх самого helper; skip вне 0..16 заменяется нулём. Возвращает Trace
// с короткими именами файлов без абсолютных путей и без аргументов функций.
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

// Frames возвращает отдельную копию кадров trace в исходном порядке.
// Вызывающий владеет slice и может менять его без изменения Trace.
func (trace Trace) Frames() []StackFrame { return append([]StackFrame(nil), trace.frames...) }

// MarshalJSON возвращает JSON массива безопасных кадров trace и ошибку encoder.
// Параметров нет; содержимое cause/документа в сериализацию не добавляется.
func (trace Trace) MarshalJSON() ([]byte, error) { return json.Marshal(trace.frames) }

// validKind проверяет принадлежность kind закрытому набору операций диагностики.
func validKind(kind string) bool {
	switch kind {
	case "Open", "Search", "Filter", "Export", "Edit", "Save", "Format", "Shutdown", "Index", "Highlight", "Diagnostics", "FileIO", "Session", "Recovery":
		return true
	default:
		return false
	}
}

// validOutcome проверяет разрешённое состояние outcome без пользовательского текста.
func validOutcome(outcome string) bool {
	switch outcome {
	case "Queued", "Running", "Completed", "Cancelled", "Incomplete", "Failed", "IOStalled":
		return true
	default:
		return false
	}
}

// validCode допускает пустой либо фиксированный безопасный код отказа.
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
	// DiagnosticCode возвращает код allowlist, никогда Error()/пользовательский текст.
	DiagnosticCode() string
	// DiagnosticTrace возвращает immutable runtime trace без секретов и аргументов.
	DiagnosticTrace() Trace
}

// FromError извлекает безопасные код и Trace из err; nil даёт пустые значения.
// Обходит не более 32 причин, включая errors.Join, не вызывая Error(). Неизвестная
// ошибка даёт InternalFailure; PanicFailure имеет приоритет. Исходную ошибку
// не изменяет; произвольные строки/пути не копирует в результат.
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

// Event — численные метаданные одного шага операции. Validate проверяет enums
// и границы; имен файлов, текстов документов и поисковых строк здесь нет.
type Event struct {
	// Sequence назначается Journal.Record, не вызывающим; строго возрастает.
	Sequence uint64 `json:"sequence"`
	// OperationID — ненулевой ID операции, не имя/путь документа.
	OperationID uint64 `json:"operation_id"`
	// StepID — числовой ID файлового/вычислительного шага, ноль при отсутствии.
	StepID uint64 `json:"step_id,omitempty"`
	// Kind — allowlist вида операции, например Open/Search/FileIO.
	Kind string `json:"kind"`
	// Outcome — allowlist состояния; терминальные значения учитываются в Metrics.
	Outcome string `json:"outcome"`
	// Code — пустое значение при успехе либо безопасный код allowlist.
	Code string `json:"code,omitempty"`
	// Duration — неотрицательная длительность шага, JSON в наносекундах.
	Duration time.Duration `json:"duration_ns"`
	// WorkBytes — обработанный объём в байтах, без самого содержимого.
	WorkBytes uint64 `json:"work_bytes"`
	// Role — Bulk/State/Viewport либо пусто для события без worker очереди.
	Role string `json:"role,omitempty"`
	// QueueDepth — занятые элементы очереди, 0..QueueCapacity.
	QueueDepth int `json:"queue_depth,omitempty"`
	// QueueCapacity — вместимость очереди роли, 0..4.
	QueueCapacity int `json:"queue_capacity,omitempty"`
	// PoolBusy — занятые процессы роли, 0..PoolCapacity.
	PoolBusy int `json:"pool_busy,omitempty"`
	// PoolCapacity — процессы роли: максимум 1 для Bulk/State, 2 для Viewport.
	PoolCapacity int `json:"pool_capacity,omitempty"`
	// Trace — immutable безопасные runtime кадры; пустой при обычном успехе.
	Trace Trace `json:"trace"`
}

// Validate проверяет event: ненулевой OperationID, enums, неотрицательное время,
// очередь до четырёх и вместимость pools по роли. Возвращает ErrInvalidEvent
// при нарушении, иначе nil. Файлов и глобального состояния не касается.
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

// MetricKey группирует агрегаты только по allowlist Kind, Outcome и Code
// события; идентификаторы операций и пользовательские строки не являются ключами.
type MetricKey struct{ Kind, Outcome, Code string }

// Metric накапливает терминальные исходы. uint64 счётчики насыщаются,
// Overflowed сохраняет факт переполнения, поэтому ноль не маскирует overflow.
type Metric struct {
	// Operations — число терминальных событий данного ключа.
	Operations uint64
	// Errors — события с code, Failed или IOStalled.
	Errors uint64
	// Bytes — сумма WorkBytes терминальных событий в байтах.
	Bytes uint64
	// DurationNS — сумма длительностей терминальных событий в наносекундах.
	DurationNS uint64
	// Overflowed истинен после хотя бы одного насыщения любого счётчика.
	Overflowed bool
}

// addMetric складывает value/delta с насыщением и флагом переполнения uint64.
func addMetric(value, delta uint64) (uint64, bool) {
	if delta > math.MaxUint64-value {
		return math.MaxUint64, true
	}
	return value + delta, false
}

// Journal хранит до capacity последних событий и агрегаты фиксированных enums.
// Record/Snapshot/Metrics защищены mu, Flush сериализуется отдельным flushMu;
// файловый доступ делегирован Sink и не выполняется под mutex кольца.
type Journal struct {
	// mu защищает кольцо и агрегаты; flushMu допускает одного отправителя.
	mu      sync.Mutex
	flushMu sync.Mutex
	// events — фиксированное кольцо; next — индекс следующей записи, count — размер.
	events []Event
	next   int
	count  int
	// seq — последний назначенный ID, flushed — последний успешно переданный sink.
	seq     uint64
	flushed uint64
	// metrics агрегирует только конечное множество допустимых enum ключей.
	metrics map[MetricKey]Metric
}

// New создаёт ограниченный кольцевой Journal ёмкостью capacity от 1 до 1024.
// Возвращает новый журнал либо ErrInvalidEvent; горутин и файлов не создаёт.
// Вызывающий владеет журналом и явно вызывает Record/Flush.
func New(capacity int) (*Journal, error) {
	if capacity < 1 || capacity > 1024 {
		return nil, ErrInvalidEvent
	}
	return &Journal{events: make([]Event, capacity), metrics: make(map[MetricKey]Metric)}, nil
}

// Record валидирует event, присваивает монотонный Sequence и записывает копию
// в кольцо, вытесняя старейшую. Терминальные события обновляют метрики с насыщением.
// Возвращает ErrInvalidEvent при неверных полях/исчерпанном Sequence, иначе nil.
// Trace заимствуется как immutable значение; I/O выполняет отдельный Flush.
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

// Snapshot возвращает отдельный slice сохранённых Event от старых к новым.
// Кольцевой журнал не изменяет; вложенные Trace остаются immutable значениями.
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

// Metrics возвращает независимую map агрегатов по Kind/Outcome/Code.
// Изменение возвращённой map не меняет журнал; счётчики при переполнении насыщены.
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
	// WriteEvent заимствует JSONL bytes до возврата; ctx задаёт срок/отмену.
	// nil подтверждает приём записи, ошибка не подтверждает ни запись, ни Sync.
	WriteEvent(context.Context, []byte) error
}

// sinkError сохраняет причину I/O, но скрывает её потенциально чувствительный текст.
type sinkError struct{ cause error }

// Error выдаёт фиксированную безопасную строку без текста ошибки sink.
func (err sinkError) Error() string {
	return "не удалось записать локальную диагностику"
}

// Unwrap сохраняет исходную причину sink для errors.Is/As, не для журналирования.
func (err sinkError) Unwrap() error { return err.cause }

// Flush передаёт ещё не отправленные события в sink построчным JSON под ctx.
// ctx и sink обязательны; sink заимствует байты только на время WriteEvent.
// Возвращает ErrBusy при другом Flush, ErrInvalidEvent при nil аргументах,
// ошибку контекста либо обёрнутую ошибку sink. Cursor продвигается после каждого
// успешного WriteEvent; неудачная запись не подтверждает доставку/долговечность.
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
