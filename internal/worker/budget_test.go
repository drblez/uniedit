package worker

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

func memoryGovernor(t *testing.T) (*MemoryGovernor, time.Time) {
	t.Helper()
	now := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	governor, err := NewMemoryGovernor(DefaultBudget())
	if err != nil {
		t.Fatal(err)
	}
	if err := governor.UpdateMemory(MemorySnapshot{AvailableBytes: 1 << 30, RSSBytes: 128 << 20, ObservedAt: now}); err != nil {
		t.Fatal(err)
	}
	return governor, now
}

func TestChunkShrinksUnderPressureWithoutTruncatingWork(t *testing.T) {
	governor, now := memoryGovernor(t)
	available := DefaultBudget().OSReserveBytes + DefaultBudget().PriorityReserveBytes + 1024 + 100000
	if err := governor.UpdateMemory(MemorySnapshot{AvailableBytes: available, RSSBytes: 128 << 20, ObservedAt: now}); err != nil {
		t.Fatal(err)
	}
	remaining := uint64(1 << 20)
	for remaining != 0 {
		size, lease, err := governor.ReserveChunk(context.Background(), BulkRole, Editing, remaining, 1, PeakEstimate{Known: true}, now)
		if err != nil || size == 0 || size > 100000 || uint64(size) > remaining {
			t.Fatalf("небезопасная порция: %d %v", size, err)
		}
		remaining -= uint64(size)
		lease.Release()
	}
	if governor.Stats().Pending != 0 {
		t.Fatal("кредиты порций остались занятыми")
	}
}

func TestChunkIsGrantedWithoutMemory(t *testing.T) {
	governor, now := memoryGovernor(t)
	if err := governor.UpdateMemory(MemorySnapshot{AvailableBytes: 1, RSSBytes: 128 << 20, ObservedAt: now}); err != nil {
		t.Fatal(err)
	}
	size, lease, err := governor.ReserveChunk(context.Background(), BulkRole, Editing, 1<<20, 1, PeakEstimate{Known: true}, now)
	if err != nil || size != 1 {
		t.Fatalf("порция не выдана: %d %v", size, err)
	}
	lease.Release()
}

func TestFullIsPreferredUntilActualBudgetRequiresWindow(t *testing.T) {
	governor, now := memoryGovernor(t)
	mode, lease, err := governor.ChooseBuffer(context.Background(), Editing,
		PeakEstimate{Known: true, NativeText: 64 << 20, NativeStyles: 64 << 20},
		PeakEstimate{Known: true, NativeText: 4 << 20}, now)
	if err != nil || mode != FullBuffer {
		t.Fatalf("безопасный Full не выбран: %s %v", mode, err)
	}
	lease.Release()
	mode, lease, err = governor.ChooseBuffer(context.Background(), Editing,
		PeakEstimate{Known: true, NativeText: 2 << 30}, PeakEstimate{Known: true, NativeText: 4 << 20}, now)
	if err != nil || mode != WindowedBuffer {
		t.Fatalf("не выбран безопасный Windowed: %s %v", mode, err)
	}
	lease.Release()
	mode, lease, err = governor.ChooseBuffer(context.Background(), Editing, PeakEstimate{}, PeakEstimate{Known: true}, now)
	if err != nil || mode != WindowedBuffer {
		t.Fatalf("недоказанная оценка не перевела в Windowed: %s %v", mode, err)
	}
	lease.Release()
}

func TestMemoryLimitSelectsWindowBeforeFreeMemory(t *testing.T) {
	governor, now := memoryGovernor(t)
	if err := governor.UpdateMemory(MemorySnapshot{AvailableBytes: 64 << 30, RSSBytes: 256 << 20, ObservedAt: now}); err != nil {
		t.Fatal(err)
	}
	window := PeakEstimate{Known: true, NativeText: 4 << 20}
	mode, lease, err := governor.ChooseBuffer(context.Background(), Editing, PeakEstimate{Known: true, NativeText: 3 << 30}, window, now)
	if err != nil || mode != FullBuffer {
		t.Fatalf("Full в пределах 4 ГиБ не выбран: %s %v", mode, err)
	}
	lease.Release()
	mode, lease, err = governor.ChooseBuffer(context.Background(), Editing, PeakEstimate{Known: true, NativeText: 4 << 30}, window, now)
	if err != nil || mode != WindowedBuffer {
		t.Fatalf("предел 4 ГиБ не перевёл в Windowed: %s %v", mode, err)
	}
	lease.Release()
	governor.SetMemoryLimit(8 << 30)
	mode, lease, err = governor.ChooseBuffer(context.Background(), Editing, PeakEstimate{Known: true, NativeText: 4 << 30}, window, now)
	if err != nil || mode != FullBuffer {
		t.Fatalf("заданный предел 8 ГиБ не применён: %s %v", mode, err)
	}
	lease.Release()
}

func TestReserveNeverRefusesOperation(t *testing.T) {
	governor, now := memoryGovernor(t)
	var leases []*MemoryLease
	for _, peak := range []PeakEstimate{{}, {Known: true, NativeText: 600 << 30}, {Known: true, NativeText: math.MaxUint64}} {
		lease, err := governor.Reserve(context.Background(), BulkRole, Browsing, peak, now.Add(time.Hour))
		if err != nil {
			t.Fatalf("операция отклонена: %v", err)
		}
		leases = append(leases, lease)
	}
	for range 64 {
		lease, err := governor.Reserve(context.Background(), ViewportRole, Editing, PeakEstimate{Known: true, GoBuffers: 1 << 20}, now)
		if err != nil {
			t.Fatalf("очередь claims отклонила операцию: %v", err)
		}
		leases = append(leases, lease)
	}
	for _, lease := range leases {
		lease.Release()
	}
	if stats := governor.Stats(); stats.Pending != 0 || stats.ReservedBytes != 0 {
		t.Fatalf("резервы не освобождены: %+v", stats)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := governor.Reserve(ctx, BulkRole, Editing, PeakEstimate{Known: true}, now); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := (PeakEstimate{Known: true, NativeText: math.MaxUint64, NativeStyles: 1}).Bytes(); !errors.Is(err, ErrBudgetOverflow) {
		t.Fatal(err)
	}
}

func TestReservationsAreAccountedAndReleasedOnce(t *testing.T) {
	governor, now := memoryGovernor(t)
	lease, err := governor.Reserve(context.Background(), BulkRole, Editing, PeakEstimate{Known: true, NativeText: 600 << 20}, now)
	if err != nil {
		t.Fatal(err)
	}
	if governor.fits(BulkRole, Editing, PeakEstimate{Known: true, NativeText: 400 << 20}) {
		t.Fatal("не учтена уже принятая аллокация")
	}
	lease.Release()
	lease.Release()
	if governor.Stats().ReservedBytes != 0 || governor.Stats().Pending != 0 {
		t.Fatal("двойной возврат кредита или утечка")
	}
}

func TestAllocatedReleasesClaimWithStaleSnapshot(t *testing.T) {
	governor, now := memoryGovernor(t)
	lease, err := governor.Reserve(context.Background(), BulkRole, Editing, PeakEstimate{Known: true, GoBuffers: 1 << 20}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Allocated(MemorySnapshot{AvailableBytes: 800 << 20, RSSBytes: 129 << 20, ObservedAt: now.Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}
	if governor.Stats().Pending != 0 || governor.memory.ObservedAt != now {
		t.Fatal("устаревший снимок заменил текущий или резерв не снят")
	}
}

func TestQueueBackpressureAndClose(t *testing.T) {
	queue := NewQueue()
	for i := uint64(1); i <= 4; i++ {
		if err := queue.TryPush(context.Background(), Batch{RequestID: i, OperationID: 1, PayloadBytes: 256 << 10}); err != nil {
			t.Fatal(err)
		}
	}
	if err := queue.TryPush(context.Background(), Batch{RequestID: 5, OperationID: 1}); !errors.Is(err, ErrBusy) {
		t.Fatal("нет обратного давления")
	}
	queue.Close()
	if err := queue.TryPush(context.Background(), Batch{RequestID: 6, OperationID: 1}); !errors.Is(err, ErrQueueClosed) {
		t.Fatal(err)
	}
	for i := uint64(1); i <= 4; i++ {
		batch, err := queue.Next(context.Background())
		if err != nil || batch.RequestID != i {
			t.Fatalf("потеря принятой порции: %+v %v", batch, err)
		}
	}
	if _, err := queue.Next(context.Background()); !errors.Is(err, ErrQueueClosed) {
		t.Fatal(err)
	}
}
