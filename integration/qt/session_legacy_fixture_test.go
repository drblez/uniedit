//go:build integration

package qtprobe

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
)

// registryFixture — прямой backend только изолированной legacy fixture после
// подтверждённого выхода всех workers. Формат записей создаёт production codec.
type registryFixture struct{ file *os.File }

// ReadAt читает фиксированную metadata теста с проверкой отмены.
func (b registryFixture) ReadAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return b.file.ReadAt(p, offset)
}

// WriteAt пишет metadata теста, не документ пользователя.
func (b registryFixture) WriteAt(ctx context.Context, p []byte, offset int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return b.file.WriteAt(p, offset)
}

// Sync закрепляет законченный registry перед следующим controller.
func (b registryFixture) Sync(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.file.Sync()
}

// Size возвращает размер fixture файла.
func (b registryFixture) Size(ctx context.Context) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s, err := b.file.Stat()
	if err != nil {
		return 0, err
	}
	return uint64(s.Size()), nil
}

// legacyRegistry получает последние записи либо создаёт заданный старый выбор
// из уже существующих валидных checkpoints. Меняется только State этого теста.
func legacyRegistry(t *testing.T, state string, replace []session.RegistryEntry) map[document.DocumentID]session.RegistryEntry {
	t.Helper()
	path := filepath.Join(state, fmt.Sprintf("%s-%016x-%016x.bin", platform.ManifestObject, 1, 1))
	file, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if replace != nil {
		if err = file.Truncate(0); err != nil {
			t.Fatal(err)
		}
	}
	latest := map[document.DocumentID]session.RegistryEntry{}
	registry, err := session.OpenRegistry(t.Context(), registryFixture{file}, func(e session.RegistryEntry) error { latest[e.DocumentID] = e; return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range replace {
		if err = registry.Append(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		latest[e.DocumentID] = e
	}
	return latest
}

// TestDesktopLegacyDuplicateSession проверяет уже накопленные записи preview.2:
// clean aliases закрываются, dirty WAL не теряется и открывается отдельной копией.
func TestDesktopLegacyDuplicateSession(t *testing.T) {
	for _, dirty := range []bool{false, true} {
		t.Run(map[bool]string{false: "clean", true: "dirty_recovery"}[dirty], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "old.log")
			original := "source\n"
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}}
			h := sessionDesktop(t, options)
			opened := h.wait("Opened")
			if dirty {
				if !commitIME(h.handle(), "я") {
					t.Fatal("edit")
				}
				h.wait("Edited")
			}
			h.stop()
			older := legacyRegistry(t, options.StatePath, nil)[opened.DocumentID]
			discard := older
			discard.Discard = true
			legacyRegistry(t, options.StatePath, []session.RegistryEntry{discard})
			options.Startup.Paths = nil
			h, _ = sessionStart(t, options)
			h.stop()
			entries := legacyRegistry(t, options.StatePath, nil)
			var newer session.RegistryEntry
			for id, e := range entries {
				if id != older.DocumentID && !e.Closed {
					newer = e
				}
			}
			if newer.DocumentID == 0 {
				t.Fatal("replacement absent")
			}
			// Старая версия оставляла старые clean/dirty записи рядом с новой копией.
			older.Closed, older.Discard = false, false
			legacyRegistry(t, options.StatePath, []session.RegistryEntry{older, newer})
			h, e := sessionStart(t, options)
			expected := uint64(1)
			if dirty {
				expected = 2
			}
			if e.Kind != "Restored" || e.Bytes != expected {
				t.Fatal("legacy restore", e)
			}
			if dirty {
				liveSelectTab(t, 0)
				h.clipboard("я" + original)
				liveSelectTab(t, 1)
				h.clipboard(original)
				liveSelectTab(t, 0)
				if !closeTab(0) {
					t.Fatal("copy close")
				}
				h.answer(2, "")
				h.wait("Closed")
			}
			if !closeTab(0) {
				t.Fatal("file close")
			}
			h.wait("Closed")
			h.stop()
			for range 2 {
				h, e = sessionStart(t, options)
				if e.Kind != "Initialized" {
					t.Fatal("legacy resurrected", e)
				}
				h.stop()
			}
		})
	}
}
