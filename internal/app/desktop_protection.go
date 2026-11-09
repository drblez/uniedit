package app

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"sync"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopProtection владеет одной горутиной Sync для всех открытых WAL.
// Список меняется только под mu, I/O выполняется без удержания registry mutex.
type desktopProtection struct {
	mu   sync.Mutex
	logs map[*session.WAL]*document.Document
	seen map[*session.WAL]session.ProtectionStatus
	stop context.CancelFunc
	done chan error
}

// newDesktopProtection запускает один coordinator, независимый от Qt и его диалогов.
func newDesktopProtection(ctx context.Context) *desktopProtection {
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	var once sync.Once
	p := &desktopProtection{logs: map[*session.WAL]*document.Document{}, seen: map[*session.WAL]session.ProtectionStatus{}, stop: func() { once.Do(func() { close(stop) }) }, done: make(chan error, 1)}
	go func() {
		p.done <- Guard(0, Save, func() error {
			defer cancel()
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			operation := uint64(1) << 63
			var failure error
			for {
				select {
				case <-stop:
					return failure
				case <-ticker.C:
					p.mu.Lock()
					logs := make([]*session.WAL, 0, len(p.logs))
					for log := range p.logs {
						logs = append(logs, log)
					}
					p.mu.Unlock()
					for _, log := range logs {
						state := log.Snapshot()
						if state.Failed || state.CommittedSequence == state.DurableSequence {
							continue
						}
						operation++
						if err := log.Sync(worker.WithOperationID(ctx, operation)); err != nil {
							failure = errors.Join(failure, err)
						}
					}
				}
			}
		})
	}()
	return p
}

// add регистрирует опубликованный WAL; одна запись не создаёт отдельного таймера.
func (p *desktopProtection) add(log *session.WAL, doc *document.Document) {
	p.mu.Lock()
	p.logs[log] = doc
	p.mu.Unlock()
}

// remove прекращает будущие Sync после явного закрытия документа.
func (p *desktopProtection) remove(log *session.WAL) {
	p.mu.Lock()
	delete(p.logs, log)
	delete(p.seen, log)
	p.mu.Unlock()
}

// observe читает только атомарные статусы WAL, даже когда Sync заблокирован.
// Вызывается transport loop раз в секунду; callbacks не выполняют файловый I/O.
func (p *desktopProtection) observe(emit func(DesktopEvent)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for log, doc := range p.logs {
		current := session.ObserveProtection(log.Snapshot(), time.Now())
		previous, known := p.seen[log]
		_ = doc.SetRecovery(current.Recovery)
		if !known || current.Recovery != previous.Recovery || current.DurableSequence != previous.DurableSequence {
			kind := "Protected"
			if current.Recovery == document.Lagging {
				kind = "ProtectionLagging"
			}
			if current.BlockInput {
				kind = "ProtectionFailed"
			}
			emit(DesktopEvent{Kind: kind, DocumentID: doc.Snapshot().ID, Bytes: current.DurableSequence})
		}
		p.seen[log] = current
	}
}
