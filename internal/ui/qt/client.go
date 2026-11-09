package qt

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"
)

// Client маршрутизирует ACK одного transport poll к рабочему владельцу операций.
// Pending ограничен C ABI queue capacity; ни Call, ни ожидание ACK не создаёт
// горутины. Владелец продолжает Poll/Deliver, пока рабочий контур закрывает views.
type Submitter interface{ Submit(Request) error }
type Client struct {
	mu      sync.Mutex
	native  Submitter
	next    uint64
	pending map[uint64]chan Event
	// abandoned помечает только pending ACK после таймаута Call (не более4).
	abandoned map[uint64]bool
}
type Receipt struct {
	ID    uint64
	reply <-chan Event
}

func NewClient(native Submitter) *Client {
	return &Client{native: native, pending: map[uint64]chan Event{}, abandoned: map[uint64]bool{}}
}
func IsStatus(err error, status Status) bool {
	var fault *Error
	return errors.As(err, &fault) && fault.Status == status
}
func (c *Client) Pending() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.pending) }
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
// и может закрыть уже созданный объект. Если GUI не ответил за 3 с, outcome
// неизвестен: pending остаётся до позднего ACK, автоматического retry нет.
func (c *Client) Call(ctx context.Context, request Request, payload []byte) (Event, error) {
	if ctx == nil {
		return Event{}, &Error{Status: Invalid}
	}
	submitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ticker := time.NewTicker(8 * time.Millisecond)
	defer ticker.Stop()
	var receipt Receipt
	for {
		if err := submitCtx.Err(); err != nil {
			return Event{}, err
		}
		var err error
		receipt, err = c.Start(request, payload)
		if err == nil {
			break
		}
		if !IsStatus(err, Busy) {
			return Event{}, err
		}
		select {
		case <-submitCtx.Done():
			return Event{}, submitCtx.Err()
		case <-ticker.C:
		}
	}
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	// Этот этап ограничен своим timer, но сохраняет фактический ACK при Cancel.
	select {
	case event := <-receipt.reply:
		if event.Status != OK {
			return event, errors.Join(&Error{Status: event.Status}, ctx.Err())
		}
		return event, ctx.Err()
	case <-timeout.C:
		c.abandon(receipt)
		return Event{}, errors.Join(context.DeadlineExceeded, ctx.Err())
	}
}
