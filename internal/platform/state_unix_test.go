//go:build linux || darwin

package platform

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Только тестовый permit. Реальный BeginIO/permit/EndIO проверяется worker/integration.
type recordingGate struct {
	next   uint64
	active map[uint64]bool
	calls  []IOCall
	deny   CallKind
}

func TestDirectoryBarrierRequiresStateWriterAndPropagatesFailure(t *testing.T) {
	dir, gate, _ := stateTestRoot(t)
	ctx := context.Background()
	for _, policy := range []ServicePolicy{{}, {ReadOnly: true}, {StateWriter: true, ReadOnly: true}, {StateWriter: true}} {
		service := NewIOService(policy)
		handle, err := service.keep(serviceObject{directory: dir})
		if err != nil {
			t.Fatal(err)
		}
		before := len(gate.calls)
		_, err = service.Execute(ctx, gate, ServiceRequest{Command: SyncDirectoryCommand, Handle: handle})
		if !policy.StateWriter || policy.ReadOnly {
			if !errors.Is(err, ErrPermissions) || len(gate.calls) != before {
				t.Fatal("роль обошла barrier policy", err)
			}
			continue
		}
		if err != nil || len(gate.calls) != before+1 || gate.calls[before].Kind != SyncCall {
			t.Fatal("barrier не выполнила Sync", err)
		}
		gate.deny = SyncCall
		_, err = service.Execute(ctx, gate, ServiceRequest{Command: SyncDirectoryCommand, Handle: handle})
		gate.deny = ""
		if !errors.Is(err, context.Canceled) {
			t.Fatal("ошибка barrier потеряна", err)
		}
	}
}

func TestSealedCacheRejectsFurtherWritesWithoutSyscall(t *testing.T) {
	dir, gate, _ := stateTestRoot(t)
	service := NewIOService(ServicePolicy{StateWriter: true})
	root, err := service.keep(serviceObject{directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	name := ObjectName{Kind: CacheObject, ID: 44, Generation: 2}
	payload, err := json.Marshal(OpenObjectArgs{Name: name, Mode: CreateNew})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	opened, err := service.Execute(ctx, gate, ServiceRequest{Command: OpenObjectCommand, Handle: root, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := service.Execute(ctx, gate, ServiceRequest{Command: CloseFileCommand, Handle: opened.Handle}); err != nil {
			t.Error(err)
		}
	}()
	if _, err = service.Execute(ctx, gate, ServiceRequest{Command: WriteAtCommand, Handle: opened.Handle, Payload: []byte("abc")}); err != nil {
		t.Fatal(err)
	}
	if _, err = service.Execute(ctx, gate, ServiceRequest{Command: SyncCommand, Handle: opened.Handle}); err != nil {
		t.Fatal(err)
	}
	if err = service.SealCacheObject(opened.Handle); err != nil {
		t.Fatal(err)
	}
	got, mode, sealed, err := service.StateObjectInfo(opened.Handle)
	if err != nil || got != name || mode != CreateNew || !sealed {
		t.Fatal(got, mode, sealed, err)
	}
	before := len(gate.calls)
	if _, err = service.Execute(ctx, gate, ServiceRequest{Command: WriteAtCommand, Handle: opened.Handle, Payload: []byte("bad")}); !errors.Is(err, ErrPermissions) {
		t.Fatal(err)
	}
	if len(gate.calls) != before {
		t.Fatal("sealed write дошёл до файлового syscall")
	}
	read, err := service.Execute(ctx, gate, ServiceRequest{Command: ReadAtCommand, Handle: opened.Handle, ReadBytes: 3})
	if err != nil || string(read.Payload) != "abc" {
		t.Fatal(read, err)
	}
}

func (g *recordingGate) AcquireFile(ctx context.Context) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(g.active) >= 16 {
		return 0, ErrInvalid
	}
	if g.active == nil {
		g.active = make(map[uint64]bool)
	}
	g.next++
	g.active[g.next] = true
	return g.next, nil
}
func (g *recordingGate) ReleaseFile(id uint64) { delete(g.active, id) }
func (g *recordingGate) Do(ctx context.Context, call IOCall, action func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !g.active[call.Handle] || call.Bytes > 256<<10 {
		return ErrInvalid
	}
	g.calls = append(g.calls, call)
	if call.Kind == g.deny {
		return context.Canceled
	}
	return action()
}
func stateTestRoot(t *testing.T) (*StateDir, *recordingGate, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "private", "state")
	gate := &recordingGate{}
	dir, err := OpenStateRoot(context.Background(), gate, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dir.Close(context.Background()); err != nil {
			t.Error(err)
		}
		if len(gate.active) != 0 {
			t.Error("утекли дескрипторы", gate.active)
		}
	})
	return dir, gate, path
}

func TestStateIOUsesPrivateDescriptorsAndBoundedCalls(t *testing.T) {
	dir, gate, path := stateTestRoot(t)
	ctx := context.Background()
	name := ObjectName{RootObject, 1, 1}
	file, err := dir.OpenObject(ctx, name, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteAt(ctx, []byte("root\x00page"), 0); err != nil {
		t.Fatal(err)
	}
	if err = file.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 9)
	if n, err := file.ReadAt(ctx, buf, 0); err != nil || n != 9 || string(buf) != "root\x00page" {
		t.Fatal(n, err, buf)
	}
	if _, err = file.WriteAt(ctx, make([]byte, (256<<10)+1), 0); !errors.Is(err, ErrInvalid) {
		t.Fatal("неограниченный вызов", err)
	}
	if err = file.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = file.ReadAt(ctx, buf, 0); !errors.Is(err, ErrClosed) {
		t.Fatal("закрытый handle доступен", err)
	}
	for _, pair := range []struct {
		path string
		mode os.FileMode
	}{{path, 0700}, {filepath.Join(path, objectFilename(name)), 0600}} {
		info, err := os.Stat(pair.path)
		if err != nil || info.Mode().Perm() != pair.mode {
			t.Fatal(pair, info, err)
		}
	}
	space, err := dir.Space(ctx)
	if err != nil || space.CapacityBytes == 0 || space.AvailableBytes > space.CapacityBytes || space.ObservedAt.IsZero() {
		t.Fatal(space, err)
	}
	kinds := map[CallKind]bool{}
	for _, call := range gate.calls {
		kinds[call.Kind] = true
	}
	for _, kind := range []CallKind{OpenCall, StatCall, MkdirCall, ReadCall, WriteCall, SyncCall, CloseCall, SpaceCall} {
		if !kinds[kind] {
			t.Fatal("нет контроля вызова", kind)
		}
	}
}

func TestStateRefusesSymlinksHardlinksFIFOAndLoosePermissions(t *testing.T) {
	dir, _, path := stateTestRoot(t)
	ctx := context.Background()
	for i, kind := range []string{"link", "hardlink", "fifo", "permissions"} {
		name := ObjectName{CacheObject, uint64(i + 1), 1}
		target := filepath.Join(path, objectFilename(name))
		outside := filepath.Join(t.TempDir(), "data")
		if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
			t.Fatal(err)
		}
		var err error
		switch kind {
		case "link":
			err = os.Symlink(outside, target)
		case "hardlink":
			err = os.Link(outside, target)
		case "fifo":
			err = unix.Mkfifo(target, 0600)
		case "permissions":
			err = os.WriteFile(target, []byte("secret"), 0644)
		}
		if err != nil {
			t.Fatal(err)
		}
		file, err := dir.OpenObject(ctx, name, ReadOnly)
		if err == nil {
			t.Fatal("небезопасный объект принят", kind)
		}
		if file != nil {
			if err = file.Close(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestStateRootDoesNotFollowAnySymlink(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	actual := filepath.Join(base, "actual")
	if err = os.Mkdir(actual, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err = os.Symlink(actual, alias); err != nil {
		t.Fatal(err)
	}
	gate := &recordingGate{}
	dir, err := OpenStateRoot(context.Background(), gate, filepath.Join(alias, "child"))
	if err == nil {
		t.Fatal("ссылка пройдена")
	}
	if dir != nil {
		if err = dir.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = os.Stat(filepath.Join(actual, "child")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("создан каталог за ссылкой", err)
	}
	if len(gate.active) != 0 {
		t.Fatal("дескриптор потерял владельца")
	}
}

func TestDeniedIOCannotCreateOrWrite(t *testing.T) {
	dir, gate, path := stateTestRoot(t)
	ctx := context.Background()
	name := ObjectName{WALObject, 1, 1}
	gate.deny = OpenCall
	if _, err := dir.OpenObject(ctx, name, CreateNew); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(path, objectFilename(name))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Open исполнен без permit", err)
	}
	gate.deny = ""
	file, err := dir.OpenObject(ctx, name, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	gate.deny = WriteCall
	if _, err = file.WriteAt(ctx, []byte("wal"), 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	gate.deny = ""
	if err = file.Close(ctx); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(path, objectFilename(name)))
	if err != nil || len(data) != 0 {
		t.Fatal("Write исполнен без permit", err)
	}
}

func TestDirectoryCapabilitySurvivesPathReplacement(t *testing.T) {
	dir, _, path := stateTestRoot(t)
	moved := path + "-old"
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	name := ObjectName{BaseObject, 10, 1}
	file, err := dir.OpenObject(context.Background(), name, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	if err = file.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(moved, objectFilename(name))); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(path, objectFilename(name))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("capability подменена", err)
	}
}
