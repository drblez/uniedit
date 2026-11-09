package app

import (
	"context"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestProjectionAdmissionUsesPeak проверяет один текст при разном ресурсе и
// отсутствие фиксированного размера, запрещающего Full или само редактирование.
func TestProjectionAdmissionUsesPeak(t *testing.T) {
	now := time.Unix(1, 0)
	for _, test := range []struct {
		available uint64
		want      worker.BufferChoice
	}{{8 << 30, worker.FullBuffer}, {80 << 20, worker.WindowedBuffer}} {
		g, err := worker.NewMemoryGovernor(worker.DefaultBudget())
		if err != nil {
			t.Fatal(err)
		}
		if err = g.UpdateMemory(worker.MemorySnapshot{AvailableBytes: test.available, RSSBytes: 20 << 20, ObservedAt: now}); err != nil {
			t.Fatal(err)
		}
		full, err := projectionPeak(64<<20, document.Count{Value: 65536, Known: true}, false)
		if err != nil {
			t.Fatal(err)
		}
		choice, lease, err := g.ChooseBuffer(context.Background(), worker.Editing, full, windowPeak(), now)
		if err != nil || choice != test.want {
			t.Fatal(choice, err)
		}
		lease.Release()
	}
	if _, err := projectionPeak(^uint64(0), document.Count{}, false); err == nil {
		t.Fatal("overflow")
	}
	a, _ := projectionPeak(1024, document.Count{Value: 1, Known: true}, false)
	b, _ := projectionPeak(1024, document.Count{Value: 1, Known: true}, true)
	aa, _ := a.Bytes()
	bb, _ := b.Bytes()
	if bb <= aa {
		t.Fatal("missing return hysteresis")
	}
}
