package worker

import (
	"context"
	"errors"
	"math"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/platform"
)

// FrameSender синхронно передаёт один frame, заимствуя Header/Payload до возврата.
// Send возвращает ошибку framing/транспорта; nil подтверждает запись кадра,
// не приём/исполнение parent. Параллельные sends реализация сериализует.
type FrameSender interface{ Send(Frame) error }

// jobContextKey отделяет request binding файлового gate от общего operation ID.
type jobContextKey struct{}

// gateBinding связывает request с ctx, одним pending permits каналом и
// возрастающим step; публикацию permits проверяет parent ReplyTracker.
type gateBinding struct {
	request Header
	ctx     context.Context
	permits chan Header
	step    uint64
}

// WireGate общий для файлов процесса: сохранённый StateFile использует текущий
// запрос, а не requestID того Open, который когда-то создал дескриптор.
type WireGate struct {
	// mu защищает bound/files/nextFile; callMu допускает один I/O/compute вызов.
	mu     sync.Mutex
	callMu sync.Mutex
	// sender заимствуется для кадров, bound содержит текущий request.
	sender FrameSender
	bound  *gateBinding
	// files — живые file credits, nextFile — следующий уникальный ненулевой token.
	files    map[uint64]bool
	nextFile uint64
}

// NewWireGate принимает обязательный заимствованный sender IPC кадров и
// возвращает новый gate либо ErrProtocol. Файловые кредиты пусты, request
// привязывает Server перед Handler; сам конструктор сообщений не отправляет.
func NewWireGate(sender FrameSender) (*WireGate, error) {
	if sender == nil {
		return nil, ErrProtocol
	}
	return &WireGate{sender: sender, files: make(map[uint64]bool), nextFile: 1}, nil
}

// bind связывает ровно один request с parent ctx и bounded каналом permit,
// отвергая параллельную привязку; старые файлы используют текущий request ID.
func (g *WireGate) bind(parent context.Context, request Header) (context.Context, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bound != nil {
		return nil, ErrBusy
	}
	ctx := context.WithValue(parent, jobContextKey{}, request.RequestID)
	g.bound = &gateBinding{request: request, ctx: ctx, permits: make(chan Header, 1)}
	return ctx, nil
}

// unbind снимает привязку запроса после его завершения, не освобождая файловые кредиты.
func (g *WireGate) unbind() { g.mu.Lock(); defer g.mu.Unlock(); g.bound = nil }

// binding проверяет ctx и jobContextKey текущего запроса до выдачи любого шага.
func (g *WireGate) binding(ctx context.Context) (*gateBinding, error) {
	if ctx == nil {
		return nil, ErrProtocol
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bound == nil || ctx.Value(jobContextKey{}) != g.bound.request.RequestID {
		return nil, ErrLateReply
	}
	return g.bound, nil
}

// AcquireFile принимает ctx текущего bound запроса и выдаёт ненулевой file token
// до Open. Возвращает ошибку binding/отмены, ErrBusy при 16 занятых кредитах
// или ErrBudgetOverflow при исчерпании ID. Не открывает файл: caller освобождает
// кредит лишь после доказанного отсутствия fd или успешного Close.
func (g *WireGate) AcquireFile(ctx context.Context) (uint64, error) {
	if _, err := g.binding(ctx); err != nil {
		return 0, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.files) >= 16 {
		return 0, ErrBusy
	}
	if g.nextFile == math.MaxUint64 {
		return 0, ErrBudgetOverflow
	}
	id := g.nextFile
	g.nextFile++
	g.files[id] = true
	return id, nil
}

// ReleaseFile принимает id подтверждённо закрытого/неоткрытого дескриптора
// и удаляет его кредит. Результата нет; неизвестный id безвреден. Неподтверждённый
// Close не разрешает этот вызов до физического выхода владельца.
func (g *WireGate) ReleaseFile(id uint64) { g.mu.Lock(); defer g.mu.Unlock(); delete(g.files, id) }

// FileCount возвращает число удерживаемых файловых кредитов 0..16 под mutex.
// Это не число всех системных descriptors процесса: IPC/runtime учитываются отдельно.
func (g *WireGate) FileCount() int { g.mu.Lock(); defer g.mu.Unlock(); return len(g.files) }

// permit принимает лишь совпадающие request/root/revision/window/role/step
// parent разрешения; duplicate/bounded-channel overflow не превращаются в новый permit.
func (g *WireGate) permit(header Header) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bound == nil {
		return ErrLateReply
	}
	r := g.bound.request
	if (header.Kind != PermitIOMessage && header.Kind != PermitComputeMessage) || header.OperationID != r.OperationID || header.DocumentID != r.DocumentID || header.RequestID != r.RequestID || header.ExpectedRevision != r.ExpectedRevision || header.RootID != r.RootID || header.WindowGeneration != r.WindowGeneration || header.Role != r.Role || header.StepID != g.bound.step {
		return ErrStaleReply
	}
	select {
	case g.bound.permits <- header:
		return nil
	default:
		return ErrProtocol
	}
}

// RunRegexp выделяет вычислительный шаг отдельно от I/O. action не выполняет
// файловых вызовов и не входит повторно в gate; независимый parent watchdog
// контролирует именно этот непрерываемый вызов, без срока всей операции поиска.
// RunRegexp принимает ctx bound Bulk запроса и обязательный action без I/O/
// повторного входа gate. Возвращает ошибку binding/permit/отмены/транспорта
// либо action; исполняет его синхронно лишь после parent Compute permit.
// Непрерываемый вызов контролируется watchdog процесса, не goroutine timeout.
func (g *WireGate) RunRegexp(ctx context.Context, action func() error) error {
	if action == nil {
		return ErrProtocol
	}
	g.callMu.Lock()
	defer g.callMu.Unlock()
	binding, err := g.binding(ctx)
	if err != nil {
		return err
	}
	if binding.request.Role != BulkRole {
		return ErrProtocol
	}
	g.mu.Lock()
	if binding.step == math.MaxUint64 {
		g.mu.Unlock()
		return ErrBudgetOverflow
	}
	binding.step++
	step := binding.step
	g.mu.Unlock()
	begin := binding.request
	begin.Kind = BeginComputeMessage
	begin.StepID = step
	begin.IOKind = "Regexp"
	if err = g.sender.Send(Frame{Header: begin}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case permit := <-binding.permits:
		if permit.Kind != PermitComputeMessage || permit.IOKind != "Regexp" {
			return ErrProtocol
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	actionError := action()
	end := begin
	end.Kind = EndComputeMessage
	if actionError != nil {
		end.Code = "InternalFailure"
	}
	if err = g.sender.Send(Frame{Header: end}); err != nil {
		return err
	}
	return actionError
}

// Do принимает ctx текущего запроса, checked call с file token/байтами≤256 КиБ
// и обязательный синхронный action одного syscall. Возвращает ошибку bindings/
// permit/транспорта либо action. Вызов сериализован callMu, action начинается
// только после parent permit; EndIO сохраняет PublicationEvidence даже при ошибке.
// Запросы сведений об ОС, stat по имени и unlink допускают handle=0.
func (g *WireGate) Do(ctx context.Context, call platform.IOCall, action func() error) error {
	if call.Publishing && call.Kind != platform.RenameCall && call.Kind != platform.LinkCall && call.Kind != platform.ReplaceFileCall && call.Kind != platform.OpenCall && call.Kind != platform.WriteCall || call.ConfirmsDurability && call.Kind != platform.SyncCall {
		return ErrProtocol
	}
	if action == nil || call.Bytes > MaxPayloadBytes || !validIOKind(string(call.Kind)) {
		return ErrProtocol
	}
	g.callMu.Lock()
	defer g.callMu.Unlock()
	binding, err := g.binding(ctx)
	if err != nil {
		return err
	}
	g.mu.Lock()
	if !g.files[call.Handle] && !(call.Handle == 0 && (call.Kind == platform.SystemInfoCall || call.Kind == platform.StatCall || call.Kind == platform.UnlinkCall)) {
		g.mu.Unlock()
		return ErrProtocol
	}
	if binding.step == math.MaxUint64 {
		g.mu.Unlock()
		return ErrBudgetOverflow
	}
	binding.step++
	step := binding.step
	g.mu.Unlock()
	begin := binding.request
	begin.Kind = BeginIOMessage
	begin.StepID = step
	begin.IOKind = string(call.Kind)
	begin.IOBytes = call.Bytes
	begin.Handle = call.Handle
	begin.Publishing = call.Publishing
	begin.Published = false
	begin.Durable = false
	if err = g.sender.Send(Frame{Header: begin}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case permit := <-binding.permits:
		if permit.IOKind != begin.IOKind || permit.Handle != begin.Handle || permit.IOBytes != begin.IOBytes || permit.Publishing != begin.Publishing {
			return ErrProtocol
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	actionError := action()
	end := begin
	end.Kind = EndIOMessage
	end.Published = call.Publishing && actionError == nil
	var evidence platform.PublicationEvidence
	if actionError != nil && errors.As(actionError, &evidence) {
		end.Published = evidence.PublicationConfirmed()
	}
	end.Durable = call.ConfirmsDurability && actionError == nil
	if actionError != nil {
		end.Code = "IOFailure"
	}
	if err = g.sender.Send(Frame{Header: end}); err != nil {
		return err
	}
	return actionError
}
