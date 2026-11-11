//go:build integration

package integration_test

import (
	"git.drblez.ru/drblez/uniedit/internal/worker"
	"testing"
	"time"
)

// Фальшивый вызов не доказывает прерываемость драйвера. Проверяется независимая
// реакция контроллера: срок шага только помечает его долгим, отмена пользователя
// ведёт к Kill и удержанию владельца/ресурса без подтверждённого Exit.
func TestEveryFileCallHasIndependentDeadlineAndStalledOwner(t *testing.T) {
	for _, kind := range []string{"Open", "Stat", "Enumerate", "Permissions", "ReadAt", "WriteAt", "Sync", "Close", "Rename", "Link", "ReplaceFile"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Unix(100, 0)
			monitor, err := worker.NewIOMonitor(worker.DefaultIOPolicy())
			if err != nil {
				t.Fatal(err)
			}
			if err = monitor.Start(1, 2, now); err != nil {
				t.Fatal(err)
			}
			if err = monitor.Begin(1, 2, 1, kind, false, now); err != nil {
				t.Fatal(err)
			}
			if actions := monitor.Tick(now.Add(2 * time.Second)); len(actions) != 0 || monitor.Snapshot().Phase != worker.RunningPhase || !monitor.Snapshot().Overdue {
				t.Fatal("срок шага не отмечен или отменил вызов", actions, monitor.Snapshot())
			}
			if err = monitor.Cancel(now.Add(2500 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			monitor.Tick(now.Add(2750 * time.Millisecond))
			if !monitor.Snapshot().KillRequested {
				t.Fatal("нет Kill")
			}
			monitor.Tick(now.Add(3500 * time.Millisecond))
			if monitor.Snapshot().Phase != worker.StalledPhase || !monitor.Snapshot().ResourceBlocked {
				t.Fatal("нет живого владельца", monitor.Snapshot())
			}
			monitor.Exited(now.Add(4 * time.Second))
			if monitor.Snapshot().Phase != worker.ExitedPhase {
				t.Fatal("фактический выход не учтён")
			}
		})
	}
}
