package worker

import (
	"context"
	"errors"
	"sync"
)

// ErrQueueClosed — очередь закрыта.
var ErrQueueClosed = errors.New("очередь закрыта")

// Batch содержит ссылки, не весь документ: RequestID/OperationID ненулевые,
// PayloadRef идентифицирует owned порцию, PayloadBytes≤256 КиБ — её размер.
// Владельцем payload остаётся Operation до подтверждённого завершения/отмены.
type Batch struct {
	RequestID    uint64
	OperationID  uint64
	PayloadRef   uint64
	PayloadBytes uint32
}

// Queue хранит до четырёх Batch в items. mu сериализует закрытие/push,
// closed запрещает новые порции, уже принятые доступны Next для drain.
type Queue struct {
	mu     sync.Mutex
	closed bool
	items  chan Batch
}

// NewQueue возвращает пустую owned очередь QueueCapacity=4 без фоновых goroutines.
// Payload хранится за ссылкой операции, не копируется в канал.
func NewQueue() *Queue { return &Queue{items: make(chan Batch, QueueCapacity)} }

// TryPush принимает ctx и batch с ненулевыми RequestID/OperationID и
// PayloadBytes≤256 КиБ. Возвращает ErrInvalidBudget/ошибку отмены/ErrQueueClosed
// или ErrBusy без принятия, иначе nil после одного неблокирующего enqueue.
// Operation продолжает владеть payload до обработки/подтверждённой отмены.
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

// Next под обязательным ctx ждёт одну принятую Batch либо отмену/закрытие.
// Возвращает Batch и nil или ошибку параметров/контекста/ErrQueueClosed.
// Закрытая очередь сначала отдаёт оставшиеся принятые порции для drain.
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

// Load возвращает текущее число принятых порций 0..QueueCapacity без ожидания.
// Снимок может измениться сразу после возврата; место резервирует только TryPush.
func (queue *Queue) Load() int { return len(queue.items) }
