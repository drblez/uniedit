package worker

import (
	"context"
	"errors"
	"sync"
)

var ErrQueueClosed = errors.New("очередь закрыта")

// Batch содержит ссылки, а не весь документ. Владельцем payload остаётся Operation.
type Batch struct {
	RequestID    uint64
	OperationID  uint64
	PayloadRef   uint64
	PayloadBytes uint32
}

type Queue struct {
	mu     sync.Mutex
	closed bool
	items  chan Batch
}

func NewQueue() *Queue { return &Queue{items: make(chan Batch, QueueCapacity)} }

func (queue *Queue) TryPush(ctx context.Context, batch Batch) error {
	if ctx == nil || batch.RequestID == 0 || batch.OperationID == 0 || batch.PayloadBytes > MaxPayloadBytes {
		return ErrInvalidBudget
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if queue.closed {
		return ErrQueueClosed
	}
	select {
	case queue.items <- batch:
		return nil
	default:
		return ErrBusy
	}
}

func (queue *Queue) Next(ctx context.Context) (Batch, error) {
	if ctx == nil {
		return Batch{}, ErrInvalidBudget
	}
	if err := ctx.Err(); err != nil {
		return Batch{}, err
	}
	select {
	case <-ctx.Done():
		return Batch{}, ctx.Err()
	case batch, ok := <-queue.items:
		if !ok {
			return Batch{}, ErrQueueClosed
		}
		return batch, nil
	}
}

// Close вызывается владельцем пула: новые порции запрещены, принятые доступны drain.
func (queue *Queue) Close() {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if !queue.closed {
		queue.closed = true
		close(queue.items)
	}
}

func (queue *Queue) Load() int { return len(queue.items) }
