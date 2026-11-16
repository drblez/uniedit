//go:build integration

package qtprobe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

func confirmedLanguage(t *testing.T, want uint64) {
	t.Helper()
	if !sampleLanguage() {
		t.Fatal("проба выбора языка")
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		if currentLanguage() == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("язык %d вместо %d", currentLanguage(), want)
}

// TestLanguageSelectionStylesAndRestores проверяет окраску, обычный текст и восстановление выбора.
func TestLanguageSelectionStylesAndRestores(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "source.txt")
	const text = "int main() { return 42; }\n"
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}}
	h := startDesktop(t, options)
	opened := h.wait("Opened")
	if !chooseLanguage(4) {
		t.Fatal("выбор C/C++")
	}
	h.wait("Action")
	h.wait("Styled")
	confirmedLanguage(t, 4)
	handle := h.handle()
	if !sampleStyle(handle, 0) {
		t.Fatal("проба стиля")
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline) && sampledStyle() != uint64(highlight.Keyword); {
		time.Sleep(time.Millisecond)
	}
	if sampledStyle() != uint64(highlight.Keyword) {
		t.Fatal("ключевое слово не окрашено", sampledStyle())
	}
	if !chooseLanguage(1) {
		t.Fatal("выбор обычного текста")
	}
	plain := h.wait("Action")
	if plain.Revision != opened.Revision {
		t.Fatal("выбор языка изменил текст", plain)
	}
	confirmedLanguage(t, 1)
	if !sampleStyle(handle, 0) {
		t.Fatal("проба стиля")
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline) && sampledStyle() != 0; {
		time.Sleep(time.Millisecond)
	}
	if sampledStyle() != 0 {
		t.Fatal("цвет не сброшен")
	}
	if !chooseLanguage(6) {
		t.Fatal("выбор Python")
	}
	h.wait("Action")
	h.wait("Styled")
	h.stop()
	h = startDesktop(t, options)
	h.wait("Restored")
	confirmedLanguage(t, 6)
	h.stop()
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != text {
		t.Fatal("исходный файл изменён", err)
	}
}

// TestLanguageChangeSurvivesPreviousLexerFailure связывает отказ с прежним языком.
func TestLanguageChangeSurvivesPreviousLexerFailure(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "source.json")
	if err := os.WriteFile(path, []byte("int value = 42;\n"), 0600); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}, 1), make(chan struct{}, 1)
	defer close(release)
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}},
		StyleRunner: func(ctx context.Context, pool *worker.Pool, id uint64, request highlight.BaselineRequest, digest [32]byte, files [5]*worker.RemoteFile) (highlight.BaselineReply, error) {
			if request.Key.Language == highlight.JSON {
				entered <- struct{}{}
				<-release
				return highlight.BaselineReply{}, errors.New("отказ лексера JSON")
			}
			return pool.RunLexBaseline(ctx, id, request, digest, files)
		}})
	h.wait("Opened")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("лексер не запущен")
	}
	if !chooseLanguage(4) {
		t.Fatal("выбор C/C++")
	}
	h.wait("Action")
	release <- struct{}{}
	h.wait("Styled")
	confirmedLanguage(t, 4)
	h.stop()
}
