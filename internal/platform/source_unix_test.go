//go:build linux || darwin

package platform

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalSourceHasRealIdentityAndAcceptsOrdinary0644File(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "user data.txt")
	text := []byte("ordinary\r\nя")
	if err = os.WriteFile(path, text, 0644); err != nil {
		t.Fatal(err)
	}
	gate := &recordingGate{}
	file, err := OpenLocalSource(context.Background(), gate, path)
	if err != nil {
		t.Fatal(err)
	}
	metadata := file.Metadata()
	if metadata.Identity.Validate() != nil || !metadata.Regular || metadata.Size != uint64(len(text)) || !metadata.Permissions.Readable || !metadata.Permissions.Writable || metadata.LinkCount != 1 {
		t.Fatal(metadata)
	}
	data := make([]byte, len(text))
	if _, err = file.ReadAt(context.Background(), data, 0); err != nil || string(data) != string(text) {
		t.Fatal(string(data), err)
	}
	if err = os.WriteFile(path, append(text, 'X'), 0644); err != nil {
		t.Fatal(err)
	}
	current, err := file.RefreshMetadata(context.Background())
	if err != nil || current.Identity != metadata.Identity || current.Size != metadata.Size+1 {
		t.Fatal(current, err)
	}
	if err = os.Link(path, filepath.Join(base, "another-name.txt")); err != nil {
		t.Fatal(err)
	}
	current, err = file.RefreshMetadata(context.Background())
	if err != nil || current.LinkCount != 2 || current.Identity != metadata.Identity {
		t.Fatal("новый hardlink не обнаружен", current, err)
	}
	if err = file.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(gate.active) != 0 {
		t.Fatal("файлы потеряли владельца", gate.active)
	}
}
func TestLocalSourceRejectsSymlinkDirectoryFIFOAndDeviceBeforeRead(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ordinary := filepath.Join(base, "data")
	if err = os.WriteFile(ordinary, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err = os.Symlink(ordinary, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(base, "fifo")
	if err = unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, base, fifo, "/dev/null"} {
		gate := &recordingGate{}
		file, err := OpenLocalSource(context.Background(), gate, path)
		if err == nil {
			t.Fatal("специальный источник принят", path)
		}
		if file != nil {
			if err = file.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		for _, call := range gate.calls {
			if call.Kind == ReadCall {
				t.Fatal("специальный источник прочитан", path)
			}
		}
		if len(gate.active) != 0 {
			t.Fatal("утечка дескриптора", gate.active)
		}
	}
	gate := &recordingGate{deny: StatCall}
	file, err := OpenLocalSource(context.Background(), gate, ordinary)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if file != nil {
		gate.deny = ""
		if err = file.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}
func TestLocalInspectorSatisfiesFileSourceValidation(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "text")
	if err = os.WriteFile(path, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	gate := &recordingGate{}
	file, err := source.OpenFileSource(context.Background(), LocalInspector{Gate: gate}, 1, path, source.OpenOptions{Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	if file.Version.Size != 1 || len(gate.active) != 0 {
		t.Fatal(file, gate.active)
	}
}
