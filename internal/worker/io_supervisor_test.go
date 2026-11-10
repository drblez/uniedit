package worker

import (
	"errors"
	"testing"
	"time"
)

func startedMonitor(t *testing.T) (*IOMonitor, time.Time) {
	t.Helper()
	m, err := NewIOMonitor(DefaultIOPolicy())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	if err = m.Start(1, 2, now); err != nil {
		t.Fatal(err)
	}
	return m, now
}
func TestSearchWithQuickCallsHasNoTotalThirtySecondDeadline(t *testing.T) {
	m, now := startedMonitor(t)
	for step := uint64(1); step <= 500; step++ {
		begin := now.Add(time.Duration(step) * 100 * time.Millisecond)
		if err := m.Begin(1, 2, step, "ReadAt", false, begin); err != nil {
			t.Fatal(step, err)
		}
		if err := m.End(1, 2, step, true, false, false, begin.Add(time.Millisecond)); err != nil {
			t.Fatal(step, err)
		}
		if actions := m.Tick(begin.Add(2 * time.Millisecond)); len(actions) != 0 {
			t.Fatal("общий cutoff", actions)
		}
	}
	if err := m.Complete(1, 2, now.Add(50100*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
}
func TestRegexpBudgetIsSeparateFromIOAndPublicationCannotBeCancelledAway(t *testing.T) {
	m, now := startedMonitor(t)
	if err := m.BeginRegexp(1, 2, 1, now); err != nil {
		t.Fatal(err)
	}
	if actions := m.Tick(now.Add(29 * time.Second)); len(actions) != 0 {
		t.Fatal(actions)
	}
	m.Tick(now.Add(30 * time.Second))
	if m.Snapshot().Outcome != "TimeLimit" {
		t.Fatal(m.Snapshot())
	}
	m, now = startedMonitor(t)
	if err := m.Begin(1, 2, 1, "Rename", true, now); err != nil {
		t.Fatal(err)
	}
	if err := m.Cancel(now.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	m.Exited(now.Add(2 * time.Millisecond))
	if m.Snapshot().Outcome != "RecoveryRequired" || !m.Snapshot().ResourceBlocked {
		t.Fatal("публикация объявлена отменённой", m.Snapshot())
	}
}

// TestParentSelectsOneRegexpCallBudget проверяет увеличение бюджета без общего
// cutoff и отказ отрицательного значения до изменения состояния монитора.
func TestParentSelectsOneRegexpCallBudget(t *testing.T) {
	m, now := startedMonitor(t)
	if err := m.BeginRegexpBudget(1, 2, 1, now, -time.Second); !errors.Is(err, ErrProtocol) || m.Snapshot().Active {
		t.Fatal(err, m.Snapshot())
	}
	if err := m.BeginRegexpBudget(1, 2, 1, now, time.Minute); err != nil {
		t.Fatal(err)
	}
	if actions := m.Tick(now.Add(40 * time.Second)); len(actions) != 0 {
		t.Fatal(actions)
	}
	m.Tick(now.Add(time.Minute))
	if m.Snapshot().Outcome != "TimeLimit" {
		t.Fatal(m.Snapshot())
	}
}

// TestCancelWithoutPermitBlocksOnlyUnconfirmedExit проверяет, что остановка
// владельца без выполняемого вызова не запрещает чужие обращения до Stalled.
func TestCancelWithoutPermitBlocksOnlyUnconfirmedExit(t *testing.T) {
	m, now := startedMonitor(t)
	if err := m.Cancel(now.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if m.Snapshot().ResourceBlocked {
		t.Fatal("простаивающий владелец блокирует ресурс", m.Snapshot())
	}
	m.Tick(now.Add(1001 * time.Millisecond))
	if m.Snapshot().Phase != StalledPhase || !m.Snapshot().ResourceBlocked {
		t.Fatal("неподтверждённый выход не блокирует ресурс", m.Snapshot())
	}
	m, now = startedMonitor(t)
	if err := m.Cancel(now.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	m.Exited(now.Add(2 * time.Millisecond))
	if m.Snapshot().ResourceBlocked {
		t.Fatal("подтверждённый выход требует обследования", m.Snapshot())
	}
}

func TestCancelRejectsNewPermitsAndLateResponsesCannotExtendGrace(t *testing.T) {
	m, now := startedMonitor(t)
	if err := m.Begin(1, 2, 1, "ReadAt", false, now); err != nil {
		t.Fatal(err)
	}
	if err := m.Cancel(now.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := m.Begin(1, 2, 2, "Rename", true, now.Add(2*time.Millisecond)); !errors.Is(err, ErrLateReply) {
		t.Fatal("новое разрешение после Cancel", err)
	}
	if err := m.End(1, 2, 1, true, false, false, now.Add(3*time.Millisecond)); !errors.Is(err, ErrLateReply) {
		t.Fatal(err)
	}
	m.Tick(now.Add(251 * time.Millisecond))
	if !m.Snapshot().KillRequested {
		t.Fatal("поздний EndIO продлил grace")
	}
	m.Tick(now.Add(1001 * time.Millisecond))
	if m.Snapshot().Phase != StalledPhase {
		t.Fatal(m.Snapshot())
	}
	if err := m.Inspected(); err == nil {
		t.Fatal("владелец ещё жив")
	}
	m.Exited(now.Add(2 * time.Second))
	if !m.Snapshot().ResourceBlocked {
		t.Fatal("нет обязательного обследования")
	}
}

func TestLatePublicationEvidenceUpdatesUncertainOutcome(t *testing.T) {
	m, now := startedMonitor(t)
	if err := m.Begin(1, 2, 1, "Rename", true, now); err != nil {
		t.Fatal(err)
	}
	if err := m.Cancel(now.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := m.End(1, 2, 1, true, true, false, now.Add(2*time.Millisecond)); !errors.Is(err, ErrLateReply) {
		t.Fatal(err)
	}
	if m.Snapshot().Outcome != "PublishedDurabilityUncertain" {
		t.Fatal("установленная публикация потеряна", m.Snapshot())
	}
}

// TestOwnedSaveContinuationIsNotQuarantinedButExitStillRequiresInspection
// отличает подтверждённый промежуточный RPC от неизвестной публикации после выхода.
func TestOwnedSaveContinuationIsNotQuarantinedButExitStillRequiresInspection(t *testing.T) {
	m, now := startedMonitor(t)
	if err := m.Begin(1, 2, 1, "Rename", true, now); err != nil {
		t.Fatal(err)
	}
	if err := m.End(1, 2, 1, true, false, false, now.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish(1, 2, "Completed", now.Add(2*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if !m.Snapshot().ResourceBlocked {
		t.Fatal("generic incomplete publication must remain blocked")
	}
	if err := m.continueOwnedSave(1, 2); err != nil {
		t.Fatal(err)
	}
	if m.Snapshot().ResourceBlocked {
		t.Fatal("known live owner cannot continue")
	}
	if actions := m.Tick(now.Add(time.Second)); len(actions) != 0 || m.Snapshot().ResourceBlocked {
		t.Fatal(actions, m.Snapshot())
	}
	m.Exited(now.Add(2 * time.Second))
	if !m.Snapshot().ResourceBlocked {
		t.Fatal("exit lost mandatory inspection")
	}
}
