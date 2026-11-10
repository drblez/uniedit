package worker

import (
	"context"
	"errors"
	"sync"
)

// ErrBulkYield означает кооперативную уступку derived фона пользовательскому
// заданию; это не отказ I/O, не утрата root и не повод отключить функцию навсегда.
var ErrBulkYield = errors.New("фоновая операция уступила Bulk пользовательскому заданию")

// AcquireBulk закрепляет единственный Bulk owner для многошаговой операции.
// ctx управляет ожиданием; foreground — явное пользовательское задание, false —
// производный фон. Возвращает идемпотентный release либо отмену/ErrBulkYield.
// Release вызывается после Close/Wait файлов, а не после одного RPC. Метод не
// запускает горутин/процессов; foreground может запросить безопасную уступку фона.
func (p *Pool) AcquireBulk(ctx context.Context, foreground bool) (func(), error) {
	if p == nil || ctx == nil || p.bulkAccess == nil {
		return nil, ErrProtocol
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if foreground {
		p.bulkForeground.Add(1)
		defer p.bulkForeground.Add(-1)
	} else if p.bulkForeground.Load() != 0 {
		return nil, ErrBulkYield
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.bulkAccess:
	}
	if err := ctx.Err(); err != nil {
		p.bulkAccess <- struct{}{}
		return nil, err
	}
	if !foreground && p.bulkForeground.Load() != 0 {
		p.bulkAccess <- struct{}{}
		return nil, ErrBulkYield
	}
	var once sync.Once
	return func() { once.Do(func() { p.bulkAccess <- struct{}{} }) }, nil
}

// BulkRequested сообщает текущему low-priority owner о foreground ожидании.
// Фон проверяет значение между полными I/O/compute порциями, закрывает свои files
// и освобождает lease. Само наблюдение не отменяет State/WAL либо живой worker.
func (p *Pool) BulkRequested() bool { return p != nil && p.bulkForeground.Load() != 0 }
