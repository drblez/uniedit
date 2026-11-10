//go:build integration && linux

package integration_test

import (
	"os"
	"os/exec"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// TestExportRegistryOSLockFencesIndependentPools доказывает физическую ownership
// до первой CP: второй pool не получает registry даже после CloseDirectory,
// пока прежний Bulk держит file lock. Произвольный ExportObject lock запрещён.
func TestExportRegistryOSLockFencesIndependentPools(t *testing.T) {
	a := newRemoteMatchFixture(t)
	d1, err := a.pool.OpenRootForRole(a.ctx, worker.BulkRole, a.state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	name := platform.ObjectName{Kind: platform.ExportObject, ID: 1, Generation: 1}
	f1, err := d1.OpenObject(a.ctx, name, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer f1.Close(a.ctx)
	if err = f1.LockSession(a.ctx); err != nil {
		t.Fatal(err)
	}
	probe := func(locked string) {
		t.Helper()
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestExportRegistryLockProbeProcess$", "-test.count=1")
		cmd.Env = append(os.Environ(), "UNIEDIT_EXPORT_LOCK_PROBE_STATE="+a.state, "UNIEDIT_EXPORT_LOCK_PROBE_LOCKED="+locked)
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatal("independent process lock", string(data), err)
		}
	}
	probe("1")
	if err = d1.Close(a.ctx); err != nil {
		t.Fatal(err)
	}
	probe("1")
	if err = f1.Close(a.ctx); err != nil {
		t.Fatal(err)
	}
	probe("0")
	d3, err := a.pool.OpenRootForRole(a.ctx, worker.BulkRole, a.state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer d3.Close(a.ctx)
	other, err := d3.OpenObject(a.ctx, platform.ObjectName{Kind: platform.ExportObject, ID: 2, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(a.ctx)
	if err = other.LockSession(a.ctx); err == nil {
		t.Fatal("arbitrary export file received registry lock permission")
	}
}

// TestExportRegistryLockProbeProcess запускается отдельным процессом: один
// процесс приложения по контракту владеет только четырьмя role slots.
func TestExportRegistryLockProbeProcess(t *testing.T) {
	state := os.Getenv("UNIEDIT_EXPORT_LOCK_PROBE_STATE")
	if state == "" {
		t.Skip("только subprocess oracle")
	}
	b := newRemoteMatchFixture(t)
	d, err := b.pool.OpenRootForRole(b.ctx, worker.BulkRole, state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close(b.ctx)
	f, err := d.OpenObject(b.ctx, platform.ObjectName{Kind: platform.ExportObject, ID: 1, Generation: 1}, platform.ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close(b.ctx)
	err = f.LockSession(b.ctx)
	if os.Getenv("UNIEDIT_EXPORT_LOCK_PROBE_LOCKED") == "1" {
		if err == nil {
			t.Fatal("live owner lock acquired")
		}
	} else if err != nil {
		t.Fatal("released lock unavailable", err)
	}
}
