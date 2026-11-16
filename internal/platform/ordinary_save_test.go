package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

// ordinaryFilesGate запрещает предварительные проверки прав и учитывает дескрипторы.
type ordinaryFilesGate struct {
	next uint64
	live map[uint64]bool
}

func (g *ordinaryFilesGate) AcquireFile(ctx context.Context) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	g.next++
	if g.live == nil {
		g.live = make(map[uint64]bool)
	}
	g.live[g.next] = true
	return g.next, nil
}
func (g *ordinaryFilesGate) ReleaseFile(token uint64) { delete(g.live, token) }
func (g *ordinaryFilesGate) Do(ctx context.Context, call IOCall, action func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if call.Kind == PermissionsCall {
		return ErrPermissions
	}
	return action()
}

func ordinarySaveText(t *testing.T, path string, data []byte) {
	t.Helper()
	gate := &ordinaryFilesGate{}
	ctx := t.Context()
	backend, err := OpenNativeSave(ctx, gate, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := backend.Close(context.Background()); err != nil {
			t.Error(err)
		}
		if len(gate.live) != 0 {
			t.Error("утечка дескрипторов", gate.live)
		}
	})
	temp, err := backend.CreateTemp(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for offset := 0; offset < len(data); {
		end := min(offset+256<<10, len(data))
		n, err := temp.WriteAt(ctx, data[offset:end], int64(offset))
		if err != nil || n != end-offset {
			t.Fatal(n, err)
		}
		offset = end
	}
	if err := temp.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := temp.Close(ctx); err != nil {
		t.Fatal(err)
	}
	publication, err := backend.Publish(ctx, SaveOptions{})
	if err != nil || publication != SavePublished {
		t.Fatal(publication, err)
	}
	if err := backend.RecordStage(ctx, SaveDurable); err != nil {
		t.Fatal(err)
	}
	version, known := backend.PublishedVersion()
	if !known || version.Validate() != nil || version.Size != uint64(len(data)) || version.FullHash != sha256.Sum256(data) {
		t.Fatal("версия сохранённого файла", version, known)
	}
	file, err := OpenLocalSource(ctx, gate, path)
	if err != nil {
		t.Fatal(err)
	}
	metadata := file.Metadata()
	if err := file.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if version.Identity != metadata.Identity || version.Modified != metadata.Modified {
		t.Fatal("сведения после закрытия файла", version, metadata)
	}
	actual, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(actual, data) {
		t.Fatal("содержимое сохранённого файла", err)
	}
}

func TestOrdinarySaveCreatesAndOverwritesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "файл с пробелами.txt")
	ordinarySaveText(t, path, bytes.Repeat([]byte("текст\r\n"), 100000))
	ordinarySaveText(t, path, []byte("короткий текст"))
	ordinarySaveText(t, path, nil)
}

func TestOrdinaryFilesFollowFileAndDirectoryLinks(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "исходный.txt")
	if err := os.WriteFile(target, []byte("исходный"), 0600); err != nil {
		t.Fatal(err)
	}
	fileLink := filepath.Join(directory, "ссылка.txt")
	if err := os.Symlink(target, fileLink); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(t.TempDir(), "каталог")
	if err := os.Symlink(directory, dirLink); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{fileLink, filepath.Join(dirLink, "исходный.txt")} {
		gate := &ordinaryFilesGate{}
		file, err := OpenLocalSource(t.Context(), gate, path)
		if file != nil {
			t.Cleanup(func() { _ = file.Close(context.Background()) })
		}
		if err != nil {
			t.Fatal(err)
		}
		actual := make([]byte, file.Metadata().Size)
		if _, err := file.ReadAt(t.Context(), actual, 0); err != nil {
			t.Fatal(err)
		}
		if len(actual) == 0 {
			t.Fatal("пустое содержимое")
		}
		ordinarySaveText(t, path, []byte("через ссылку"))
	}
	if info, err := os.Lstat(fileLink); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("ссылка заменена", err)
	}
	actual, err := os.ReadFile(target)
	if err != nil || string(actual) != "через ссылку" {
		t.Fatal("назначение ссылки", err)
	}
}

func TestOrdinarySaveKeepsHardLinkIdentity(t *testing.T) {
	directory := t.TempDir()
	path, alias := filepath.Join(directory, "файл.txt"), filepath.Join(directory, "другое имя.txt")
	if err := os.WriteFile(path, []byte("исходный"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	ordinarySaveText(t, alias, []byte("изменённый"))
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != "изменённый" {
		t.Fatal("жёсткая ссылка", err)
	}
}

func TestOrdinarySourceDoesNotProbeWriteAccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "только чтение.txt")
	if err := os.WriteFile(path, []byte("текст"), 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	gate := &ordinaryFilesGate{}
	file, err := OpenLocalSource(t.Context(), gate, path)
	if file != nil {
		t.Cleanup(func() { _ = file.Close(context.Background()) })
	}
	if err != nil {
		t.Fatal(err)
	}
	if !file.Metadata().Permissions.Writable {
		t.Fatal("редактирование заблокировано предварительной проверкой")
	}
}
