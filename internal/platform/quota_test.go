package platform

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDiskReservationsPreserveProtectionWithoutDocumentQuota(t *testing.T) {
	now := time.Unix(100, 0)
	g, err := NewDiskGovernor(DiskPolicy{ReserveBytes: 1024, MaxSnapshotAge: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	space := DiskSpace{AvailableBytes: 100 << 30, CapacityBytes: 200 << 30, ObservedAt: now}
	lease, err := g.Reserve(context.Background(), space, 20<<30, now)
	if err != nil {
		t.Fatal("20 ГиБ ошибочно ограничены квотой:", err)
	}
	if _, err := g.Reserve(context.Background(), space, 90<<30, now); !errors.Is(err, ErrDiskSpace) {
		t.Fatal("резерв не учтён", err)
	}
	lease.Release()
	lease.Release()
	lease, err = g.Reserve(context.Background(), space, 90<<30, now)
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()
	if _, err := g.Reserve(context.Background(), space, math.MaxUint64, now); !errors.Is(err, ErrDiskSpace) {
		t.Fatal("переполнение принято", err)
	}
	if _, err := g.Reserve(context.Background(), space, 1, now.Add(2*time.Second)); !errors.Is(err, ErrStaleSpace) {
		t.Fatal("устаревшее измерение принято", err)
	}
}

func TestProtectionNeverBecomesEvictableCache(t *testing.T) {
	for _, kind := range []ObjectKind{BaseObject, AddObject, RootObject, HistoryObject, RecoveryObject, WALObject, SessionObject, ManifestObject, TemporaryObject, CacheObject} {
		name := ObjectName{kind, 1, 1}
		if CanDeleteCache(name, false, true) != (kind == CacheObject) {
			t.Fatal("неверная очистка", kind)
		}
		if CanDeleteCache(name, true, true) || CanDeleteCache(name, false, false) {
			t.Fatal("удаление без подтверждения/при pin", kind)
		}
	}
}

func TestStatePathsAndObjectNames(t *testing.T) {
	home := t.TempDir()
	paths, err := DefaultPaths("linux", home, "", "", "")
	if err != nil || paths.State != filepath.Join(home, ".local", "state", "uniedit") {
		t.Fatal(paths, err)
	}
	// Каталог журнала вне private State: созданный раньше State, он ломал проверку прав.
	if strings.HasPrefix(paths.Logs, paths.State+string(filepath.Separator)) || paths.Logs == paths.State {
		t.Fatal("журнал внутри State", paths)
	}
	if _, err = DefaultPaths("linux", "relative", "", "relative", ""); err == nil {
		t.Fatal("относительный корень принят")
	}
	if (ObjectName{ObjectKind("../file"), 1, 1}).Validate() == nil {
		t.Fatal("имя извне принято")
	}
}
