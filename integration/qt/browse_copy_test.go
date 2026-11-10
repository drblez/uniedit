//go:build integration

package qtprobe

import (
	"bytes"
	"crypto/sha256"
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestBrowseCopyBeyond16MiBAndStreamingFallback проверяет обе ветви admission:
// полный clipboard >16 МиБ либо безопасный полный экспорт, без усечения окна.
func TestBrowseCopyBeyond16MiBAndStreamingFallback(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		name := "clipboard"
		if fallback {
			name = "export"
		}
		t.Run(name, func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "copy.log")
			chunk := bytes.Repeat([]byte("content\n"), 1<<17)
			file, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			oracle := sha256.New()
			for i := 0; i < 18; i++ {
				if _, err = file.Write(chunk); err != nil {
					t.Fatal(err)
				}
				oracle.Write(chunk)
			}
			if err = file.Close(); err != nil {
				t.Fatal(err)
			}
			options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Browse: true, Paths: []string{path}}}
			if fallback {
				options.MaxWorkingBytes = 16 << 20
			}
			h := startDesktop(t, options)
			h.wait("BrowseOpened")
			h.action(qt.SelectAllAction, "Action")
			if !triggerAction(qt.CopyAction) {
				t.Fatal("copy")
			}
			if fallback {
				h.answer(1, "")
				target := filepath.Join(base, "export.txt")
				h.answer(1, target)
				h.wait("Action")
				exported, err := os.Open(target)
				if err != nil {
					t.Fatal(err)
				}
				digest := sha256.New()
				n, err := io.Copy(digest, exported)
				closeErr := exported.Close()
				if err != nil || closeErr != nil || n != int64(len(chunk)*18) || !bytes.Equal(digest.Sum(nil), oracle.Sum(nil)) {
					t.Fatal("truncated export", n, err, closeErr)
				}
			} else {
				h.wait("Action")
				expected := bytes.Repeat(chunk, 18)
				if !checkClipboard(string(expected)) {
					t.Fatal("probe")
				}
				time.Sleep(100 * time.Millisecond)
				if !clipboardMatches() {
					t.Fatal("truncated clipboard")
				}
			}
			original, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.New()
			_, err = io.Copy(digest, original)
			closeErr := original.Close()
			if err != nil || closeErr != nil || !bytes.Equal(digest.Sum(nil), oracle.Sum(nil)) {
				t.Fatal("source changed", err, closeErr)
			}
			h.stop()
		})
	}
}
