package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
	"git.drblez.ru/drblez/uniedit/internal/platform"
)

// Handler выполняет один request под ctx с ограниченным gate и JobOutput.
// Handle возвращает Frame результата либо ошибку; request payload заимствован
// до возврата, output синхронный, физические files принадлежат worker.
// Команды не являются shell и не выполняются на GUI потоке.
type Handler interface {
	Handle(context.Context, Frame, platform.IOGate, *JobOutput) (Frame, error)
}

// frameWriter сериализует под mu кадры заимствованного writer без смешивания bytes.
type frameWriter struct {
	mu     sync.Mutex
	writer io.Writer
}

// Send синхронно сериализует заимствованный frame одним WriteFrame под mutex.
// Возвращает ошибку framing/writer; успех не подтверждает принятие кадра parent.
func (w *frameWriter) Send(frame Frame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return WriteFrame(w.writer, frame)
}

// JobOutput сохраняет request binding и sender результата. mu/lastProgress
// ограничивают Progress до одного сообщения в 100 мс без накопления текста.
type JobOutput struct {
	request      Header
	sender       FrameSender
	mu           sync.Mutex
	lastProgress time.Time
}

// Emit принимает kind Viewport/CommitBatch и заимствованный payload≤256 КиБ,
// сохраняет bindings исходного запроса и синхронно отправляет кадр.
// Возвращает ErrProtocol для иных kinds либо ошибку sender; payload должен
// оставаться неизменным до возврата. Полный документ в queue не собирается.
func (o *JobOutput) Emit(kind MessageKind, payload []byte) error {
	if kind != ViewportMessage && kind != CommitBatchMessage {
		return ErrProtocol
	}
	header := o.request
	header.Kind = kind
	return o.sender.Send(Frame{Header: header, Payload: payload})
}

// Progress принимает обработанные bytes/lines и текущее now. Возвращает
// ошибку sender либо nil; обновления чаще 100 мс подавляются без отправки.
// Передаёт только численные counters с bindings запроса, lastProgress меняется
// лишь после успешного Send. Часы и монотонность counters обеспечивает handler.
func (o *JobOutput) Progress(bytes, lines uint64, now time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.lastProgress.IsZero() && now.Sub(o.lastProgress) < 100*time.Millisecond {
		return nil
	}
	header := o.request
	header.Kind = ProgressMessage
	header.ProcessedBytes = bytes
	header.ProcessedLines = lines
	if err := o.sender.Send(Frame{Header: header}); err != nil {
		return err
	}
	o.lastProgress = now
	return nil
}

// WorkerPanic хранит скрытую cause и безопасный runtime trace паники Handler/
// transport callback. Error/DiagnosticCode не включают произвольные данные panic.
type WorkerPanic struct {
	trace diagnostics.Trace
	cause error
}

// Error возвращает фиксированную строку внутреннего отказа, скрывая cause/trace.
func (e *WorkerPanic) Error() string { return "внутренняя ошибка worker" }

// Unwrap возвращает сохранённую исходную причину для errors.Is/As.
// Полученную ошибку нельзя сериализовать в журнал без фильтрации чувствительных данных.
func (e *WorkerPanic) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// DiagnosticCode возвращает фиксированный allowlist код PanicFailure без исходного текста.
func (e *WorkerPanic) DiagnosticCode() string { return "PanicFailure" }

// DiagnosticTrace возвращает безопасный runtime Trace, nil receiver даёт
// пустой Trace. Аргументы функций и пользовательская cause в него не копируются.
func (e *WorkerPanic) DiagnosticTrace() diagnostics.Trace {
	if e == nil {
		return diagnostics.Trace{}
	}
	return e.trace
}

// runHandler ограничивает panic одного Handler безопасным WorkerPanic со стеком;
// не отменяет задним числом совершённую публикацию и не скрывает ownership.
func runHandler(ctx context.Context, handler Handler, request Frame, gate platform.IOGate, output *JobOutput) (reply Frame, err error) {
	defer func() {
		if value := recover(); value != nil {
			cause, _ := value.(error)
			err = &WorkerPanic{trace: diagnostics.CaptureTrace(1), cause: cause}
		}
	}()
	return handler.Handle(ctx, request, gate, output)
}

// Server связывает checked role с единственным handler, разделяя управление
// IPC и синхронный файловый actor. Run владеет input lifecycle отдельно от output.
type Server struct {
	role    Role
	handler Handler
}

// NewServer принимает поддержанную role и обязательный handler. Возвращает
// Server либо ErrProtocol; constructor не открывает файлов/pipe и не стартует
// фоновые задачи. Runtime lifecycle запускает один Run владельца worker.
func NewServer(role Role, handler Handler) (*Server, error) {
	if !validRole(role) || handler == nil {
		return nil, ErrProtocol
	}
	return &Server{role: role, handler: handler}, nil
}

// frameRead передаёт owned frame либо err одного IPC reader шага в управляющий loop.
type frameRead struct {
	frame Frame
	err   error
}

// jobResult возвращает frame/err завершившегося Handler без прямой записи в IPC writer.
type jobResult struct {
	frame Frame
	err   error
}

// Run владеет input и закрывает его при остановке. Файловой работой занимается
// единственная goroutine; цикл IPC остаётся доступен для permit/Cancel.
// Ожидающие задачи принадлежат очереди parent (≤4), worker одновременно принимает
// один Start. Cancel заканчивает процесс, его реальные файлы удерживаются до Exit.
// Run принимает ctx жизни child, owned input и заимствованный output IPC.
// Возвращает ошибку framing/контекста/Close либо nil штатного выхода;
// отказ Handler отправляется безопасным Failed кадром. input закрывает и
// ожидает reader goroutine. Handler выполняется отдельно
// от управляющего IPC, строго один активный Start; Cancel завершает процесс,
// не создавая ложного физического Close/Exit внутри RPC результата.
func (s *Server) Run(ctx context.Context, input io.ReadCloser, output io.Writer) (resultError error) {
	if ctx == nil || input == nil || output == nil {
		return ErrProtocol
	}
	writer := &frameWriter{writer: output}
	gate, _ := NewWireGate(writer)
	if err := writer.Send(Frame{Header: Header{Kind: HelloMessage, Role: s.role}}); err != nil {
		return err
	}
	readerCtx, stopReader := context.WithCancel(ctx)
	defer stopReader()
	frames := make(chan frameRead, 1)
	readerDone := make(chan struct{})
	go func() {
		defer func() {
			if value := recover(); value != nil {
				cause, _ := value.(error)
				fault := &WorkerPanic{trace: diagnostics.CaptureTrace(1), cause: cause}
				select {
				case frames <- frameRead{err: fault}:
				case <-readerCtx.Done():
				}
			}
			close(readerDone)
		}()
		for {
			frame, err := ReadFrame(input)
			select {
			case frames <- frameRead{frame, err}:
			case <-readerCtx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	defer func() {
		stopReader()
		closeError := input.Close()
		<-readerDone
		if resultError == nil && closeError != nil {
			resultError = closeError
		}
	}()
	var done chan jobResult
	var cancel context.CancelFunc
	var active Header
	var lastRequest uint64
	defer func() {
		if cancel != nil {
			cancel()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event := <-frames:
			if event.err != nil {
				if errors.Is(event.err, io.EOF) && done == nil {
					return nil
				}
				return event.err
			}
			frame := event.frame
			if frame.Header.Role != s.role {
				return ErrProtocol
			}
			switch frame.Header.Kind {
			case StartMessage, ReadViewportMessage:
				if done != nil || frame.Header.RequestID <= lastRequest {
					return ErrProtocol
				}
				lastRequest = frame.Header.RequestID
				jobCtx, jobCancel := context.WithCancel(ctx)
				bound, err := gate.bind(jobCtx, frame.Header)
				if err != nil {
					jobCancel()
					return err
				}
				cancel = jobCancel
				active = frame.Header
				accepted := frame.Header
				accepted.Kind = AcceptedMessage
				if err = writer.Send(Frame{Header: accepted}); err != nil {
					return err
				}
				done = make(chan jobResult, 1)
				results := done
				go func() {
					reply, err := runHandler(bound, s.handler, frame, gate, &JobOutput{request: frame.Header, sender: writer})
					results <- jobResult{reply, err}
				}()
			case PermitIOMessage, PermitComputeMessage:
				if done == nil {
					return ErrProtocol
				}
				if err := gate.permit(frame.Header); err != nil {
					return err
				}
			case CancelMessage:
				if done == nil || frame.Header.OperationID != active.OperationID || frame.Header.RequestID != active.RequestID {
					return ErrStaleReply
				}
				cancel()
				return context.Canceled
			default:
				return ErrProtocol
			}
		case result := <-done:
			gate.unbind()
			cancel()
			cancel = nil
			done = nil
			header := active
			header.Kind = CompletedMessage
			payload := result.frame.Payload
			header.Handle = result.frame.Header.Handle
			header.EOF = result.frame.Header.EOF
			if result.err != nil {
				header.Kind = FailedMessage
				header.Code = platform.ClassifyError(result.err)
				payload = nil
				if errors.Is(result.err, context.Canceled) {
					header.Code = "Cancelled"
				} else if errors.Is(result.err, ErrProtocol) || errors.Is(result.err, platform.ErrInvalid) {
					header.Code = "InvalidRequest"
				}
				var panicError *WorkerPanic
				var coded interface{ WorkerErrorCode() string }
				if errors.As(result.err, &coded) {
					if code := coded.WorkerErrorCode(); code != "" {
						if validWorkerCode(code) {
							header.Code = code
						} else {
							header.Code = "InternalFailure"
						}
					}
				}
				if errors.As(result.err, &panicError) && panicError != nil {
					header.Code = "InternalFailure"
				}
				var traced interface{ DiagnosticTrace() diagnostics.Trace }
				if header.Code == "InternalFailure" && errors.As(result.err, &traced) && len(traced.DiagnosticTrace().Frames()) > 0 {
					var err error
					payload, err = json.Marshal(struct {
						Trace diagnostics.Trace `json:"trace"`
					}{traced.DiagnosticTrace()})
					if err != nil {
						return ErrProtocol
					}
				}
			}
			if err := writer.Send(Frame{Header: header, Payload: payload}); err != nil {
				return err
			}
		}
	}
}
