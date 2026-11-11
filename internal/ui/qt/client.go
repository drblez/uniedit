package qt

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
)

// Client маршрутизирует ACK одного transport poll к рабочему владельцу операций.
// Pending ограничен C ABI queue capacity; ни Call, ни ожидание ACK не создаёт
// горутины. Владелец продолжает Poll/Deliver, пока рабочий контур закрывает views.
type Submitter interface{ Submit(Request) error }

// Client под mu маршрутизирует ACK: native заимствован, next назначает ID,
// pending хранит до четырёх reply каналов, abandoned удерживает неизвестный
// исход до позднего ACK. Poll/Deliver принадлежат отдельному controller.
type Client struct {
	mu      sync.Mutex
	native  Submitter
	next    uint64
	pending map[uint64]chan Event
	// abandoned помечает только pending ACK после прекращения ожидания Call (не более 4).
	abandoned map[uint64]bool
	// stop закрывается, когда пользователь при закрытии приложения согласился
	// прервать долгую операцию; только он прекращает ожидание ACK.
	stop <-chan struct{}
}

// Receipt содержит принятый ID и внутренний reply канал одного ACK.
// Ненулевой ID сохраняет ownership даже при последующей ошибке cleanup;
// прекращённое ожидание освобождает поздний payload через Client.abandon, без retry Submit.
type Receipt struct {
	ID    uint64
	reply <-chan Event
}

// CallTimeoutError адресует native ACK, ожидание которого прекращено по согласию
// пользователя прервать долгую операцию при закрытии. Command — только enum C ABI,
// без текста/пути; Cause сохраняет context причины.
type CallTimeoutError struct {
	Command uint32
	Cause   error
}

// Error возвращает безопасный номер команды и фиксированную причину без payload.
func (e *CallTimeoutError) Error() string {
	return fmt.Sprintf("ожидание native ACK команды %d прервано при закрытии приложения", e.Command)
}

// Unwrap возвращает context причину для errors.Is, не объявляя Submit отменённым.
func (e *CallTimeoutError) Unwrap() error { return e.Cause }

// NewClient принимает заимствованный native Submitter и канал stop, закрываемый
// по согласию пользователя прервать долгую операцию при закрытии (nil — не
// закрывается), и возвращает
// ACK router без goroutines. Nil transport обнаруживается Start как Invalid; caller
// единолично Poll/Deliver-ит native события до закрытия pending/view owners.
func NewClient(native Submitter, stop <-chan struct{}) *Client {
	return &Client{native: native, pending: map[uint64]chan Event{}, abandoned: map[uint64]bool{}, stop: stop}
}

// IsStatus принимает err и искомый status, возвращает true при совпавшем
// ненулевом Error в цепочке errors.As. Nil/typed-nil/другая ошибка дают false;
// исходную ошибку не меняет и её текст не вызывает.
func IsStatus(err error, status Status) bool {
	var fault *Error
	return errors.As(err, &fault) && fault != nil && fault.Status == status
}

// Pending возвращает число принятых запросов, ещё ожидающих ACK, до четырёх.
// Прекращённое ожидание Call сохраняет pending до позднего ACK, не создавая право retry.
func (c *Client) Pending() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.pending) }

// Start принимает request с Payload=0 и заимствованные payload bytes.
// Назначает ID, копирует данные в C++ payload и вызывает Submit без ожидания.
// Возвращает Receipt либо native/resource/Busy ошибку. Временный payload handle
// освобождает после Submit, принятый native snapshot остаётся до исполнения.
// Ненулевой Receipt даже с ошибкой последующей очистки означает принятое действие
// и требует Deliver/Call обработки фактического ACK.
func (c *Client) Start(request Request, payload []byte) (receipt Receipt, failure error) {
	if c == nil || c.native == nil {
		return Receipt{}, &Error{Status: Invalid}
	}
	c.mu.Lock()
	if len(c.pending) == QueueCapacity {
		c.mu.Unlock()
		return Receipt{}, &Error{Status: Busy}
	}
	if c.next == math.MaxUint64 {
		c.mu.Unlock()
		return Receipt{}, &Error{Status: Resource}
	}
	c.next++
	request.ID = c.next
	reply := make(chan Event, 1)
	c.pending[request.ID] = reply
	c.mu.Unlock()
	accepted := false
	defer func() {
		if !accepted {
			c.mu.Lock()
			delete(c.pending, request.ID)
			c.mu.Unlock()
		}
	}()
	if request.Payload != 0 {
		return Receipt{}, &Error{Status: Invalid}
	}
	if payload != nil {
		handle, err := NewPayload(payload)
		if err != nil {
			return Receipt{}, err
		}
		request.Payload = handle
		defer func() { failure = errors.Join(failure, FreePayload(handle)) }()
	}
	if err := c.native.Submit(request); err != nil {
		return Receipt{}, err
	}
	accepted = true
	return Receipt{ID: request.ID, reply: reply}, nil
}

// Deliver принимает event и возвращает, найден ли его ACK RequestID среди
// pending (включая abandoned). Подходящий ACK передаёт ownership payload Receipt;
// неизвестный/abandoned ACK payload освобождается здесь. Не-ACK возвращает false
// без потребления payload: его обрабатывает caller. Новых goroutines не создаёт.
func (c *Client) Deliver(event Event) bool {
	if c == nil || event.Kind != Acknowledged {
		return false
	}
	c.mu.Lock()
	reply := c.pending[event.RequestID]
	abandoned := c.abandoned[event.RequestID]
	if reply != nil {
		delete(c.pending, event.RequestID)
		delete(c.abandoned, event.RequestID)
	}
	// Отправка в заранее пустой buffered channel под mutex исключает окно между
	// удалением pending и timeout-drain: owned payload всегда имеет получателя.
	if reply != nil && !abandoned {
		reply <- event
	}
	c.mu.Unlock()
	if reply == nil || abandoned {
		if event.Payload != 0 {
			_ = FreePayload(event.Payload)
		}
		return reply != nil
	}
	return true
}

// abandon оставляет место pending до позднего ACK, но снимает владение payload
// после его прихода. Уже доставленный ACK забирается из receipt без второго reader.
func (c *Client) abandon(receipt Receipt) {
	c.mu.Lock()
	if c.pending[receipt.ID] != nil {
		c.abandoned[receipt.ID] = true
		c.mu.Unlock()
		return
	}
	var payload Handle
	select {
	case event := <-receipt.reply:
		payload = event.Payload
	default:
	}
	c.mu.Unlock()
	if payload != 0 {
		_ = FreePayload(payload)
	}
}

// После принятого Submit Cancel не уничтожает ACK: caller получает view handle
// и может закрыть уже созданный объект. Срока по часам нет: при загруженном
// процессоре GUI отвечает позже любого фиксированного срока, и такой срок давал
// отказ исправной операции. Ожидание ACK прекращает только stop из NewClient;
// тогда outcome неизвестен, pending остаётся до позднего ACK, retry нет.
// Call принимает обязательный ctx, request с Payload=0 и заимствованные payload.
// Повторяет Start при Busy до приёма либо отмены ctx/stop, затем ждёт ACK до его
// прихода или stop, сохраняя реальный исход даже при Cancel ctx. Возвращает owned
// Event и native/context ошибку либо CallTimeoutError неизвестного исхода. Caller
// освобождает event.Payload; при прекращении ожидания client сохраняет pending и
// сам освобождает payload позднего ACK. Принятый Submit не повторяется и не
// отменяется задним числом.
func (c *Client) Call(ctx context.Context, request Request, payload []byte) (Event, error) {
	if ctx == nil {
		return Event{}, &Error{Status: Invalid}
	}
	ticker := time.NewTicker(8 * time.Millisecond)
	defer ticker.Stop()
	var receipt Receipt
	var submitCleanupError error
	for {
		if err := ctx.Err(); err != nil {
			return Event{}, err
		}
		var err error
		receipt, err = c.Start(request, payload)
		if err == nil || receipt.ID != 0 {
			// Ненулевой receipt доказывает accepted Submit даже при ошибке
			// последующего FreePayload. ACK и созданный view нельзя потерять
			// или заменить повторной отправкой того же логического действия.
			submitCleanupError = err
			break
		}
		if !IsStatus(err, Busy) {
			return Event{}, err
		}
		select {
		case <-ctx.Done():
			return Event{}, ctx.Err()
		case <-c.stop:
			return Event{}, context.Canceled
		case <-ticker.C:
		}
	}
	// Отмена ctx не прерывает ожидание: фактический ACK сохраняется при Cancel.
	select {
	case event := <-receipt.reply:
		if event.Status != OK {
			return event, errors.Join(&Error{Status: event.Status}, submitCleanupError, ctx.Err())
		}
		return event, errors.Join(submitCleanupError, ctx.Err())
	case <-c.stop:
		c.abandon(receipt)
		return Event{}, &CallTimeoutError{Command: request.Kind, Cause: errors.Join(context.Canceled, submitCleanupError, ctx.Err())}
	}
}
