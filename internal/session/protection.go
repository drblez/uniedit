package session

import (
	"context"
	"errors"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
	"git.drblez.ru/drblez/uniedit/internal/document"
)

// ErrProtectionIncomplete — защита изменений не подтверждена.
var ErrProtectionIncomplete = errors.New("защита изменений не подтверждена")

// protectionError связывает безопасный статус неполной защиты, исходную причину и обезличенный стек.
type protectionError struct {
	cause error
	trace diagnostics.Trace
}

// Error возвращает безопасный текст неполной защиты без содержимого cause.
func (e protectionError) Error() string { return ErrProtectionIncomplete.Error() }

// Unwrap возвращает сохранённую исходную причину для errors.Is/As.
// Полученную ошибку нельзя сериализовать в журнал без фильтрации чувствительных данных.
func (e protectionError) Unwrap() error { return e.cause }

// Is возвращает результат сравнения target с ErrProtectionIncomplete.
func (e protectionError) Is(target error) bool { return target == ErrProtectionIncomplete }

// DiagnosticTrace возвращает сохранённый обезличенный стек сбоя защиты.
func (e protectionError) DiagnosticTrace() diagnostics.Trace { return e.trace }

// ProtectionStatus показывает Recovery, BlockInput при подтверждённом отказе WAL,
// Lag возраста неподтверждённых изменений и CommittedSequence/DurableSequence.
type ProtectionStatus struct {
	Recovery                           document.RecoveryState
	BlockInput                         bool
	Lag                                time.Duration
	CommittedSequence, DurableSequence uint64
}

// ObserveProtection не выполняет I/O и не ждёт writer mutex. UI/action gate
// вызывает его независимо от flusher, включая вложенный modal event loop Qt.
func ObserveProtection(status WALStatus, now time.Time) ProtectionStatus {
	result := ProtectionStatus{Recovery: document.Protected, CommittedSequence: status.CommittedSequence, DurableSequence: status.DurableSequence}
	if status.Failed || status.DurableSequence > status.CommittedSequence {
		result.Recovery = document.ProtectionFailed
		result.BlockInput = true
		return result
	}
	if status.CommittedSequence == status.DurableSequence {
		return result
	}
	result.Lag = max(time.Duration(0), now.Sub(status.PendingSince))
	// Отставание Sync не ограничивает ввод и не объявляет отказ защиты: при
	// загруженном процессоре или медленном диске Sync завершается позже любого
	// фиксированного срока, и ввод останавливался без сбоя записи. Отказ защиты —
	// только подтверждённая ошибка WAL (Failed) выше.
	result.Recovery = document.Lagging
	return result
}

// ProtectionLog предоставляет Snapshot без I/O и Sync(ctx), возвращающий
// ошибку при неподтверждённой записи. Физический Wait владельца выполняется отдельно.
type ProtectionLog interface {
	Snapshot() WALStatus
	Sync(context.Context) error
}

// RunFlusher запускается владельцем в одной выделенной рабочей горутине для
// State coordinator (при нескольких WAL coordinator ограничивает обход/очередь).
// Метод не создаёт горутины, не зависит от Qt timer и не трогает native очередь.
// ticks=nil использует период 1 с; injected ticks нужны controlled-clock tests.
// Caller прекращает новые Commit и дожидается I/O owner отдельно: возврат отсюда
// не подтверждает Wait worker и не разрешает удалять его файлы.
func RunFlusher(ctx context.Context, log ProtectionLog, ticks <-chan time.Time) (failure error) {
	defer func() {
		if value := recover(); value != nil {
			cause, ok := value.(error)
			if !ok {
				cause = errors.New("значение паники скрыто")
			}
			failure = protectionError{cause: cause, trace: diagnostics.CaptureTrace(2)}
		}
	}()
	if ctx == nil || log == nil {
		return document.ErrInvalid
	}
	if ticks == nil {
		timer := time.NewTicker(time.Second)
		defer timer.Stop()
		ticks = timer.C
	}
	for {
		status := log.Snapshot()
		if status.Failed {
			return protectionError{cause: ErrWALFailed}
		}
		select {
		case <-ctx.Done():
			status = log.Snapshot()
			if status.Failed || status.CommittedSequence != status.DurableSequence {
				return protectionError{cause: ctx.Err()}
			}
			return nil
		case _, ok := <-ticks:
			if !ok {
				return protectionError{cause: document.ErrInvalid}
			}
			status = log.Snapshot()
			if status.Failed {
				return protectionError{cause: ErrWALFailed}
			}
			if status.CommittedSequence == status.DurableSequence {
				continue
			}
			if err := log.Sync(ctx); err != nil {
				return protectionError{cause: err}
			}
		}
	}
}
