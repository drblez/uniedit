//go:build integration

package qtprobe

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
)

// TestSharedLexillaStylesReachEditorWithoutChangingText проверяет настоящий
// snapshot→Bulk Lexilla→verified cache→container styling для JSON/XML.
func TestSharedLexillaStylesReachEditorWithoutChangingText(t *testing.T) {
	for _, fixture := range []struct {
		name, text, token string
		role              highlight.Role
	}{{"sample.json", "{\"a\":42,\"b\":true}\n", "42", highlight.Number}, {"sample.xml", "<r a=\"я🙂\"><x/></r>\n", "r", highlight.Tag}} {
		t.Run(fixture.name, func(t *testing.T) {
			base := t.TempDir()
			path := filepath.Join(base, fixture.name)
			if err := os.WriteFile(path, []byte(fixture.text), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			events := make(chan app.DesktopEvent, 32)
			done := make(chan error, 1)
			go func() {
				done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), Startup: app.StartupOptions{Paths: []string{path}}, Observe: func(e app.DesktopEvent) { events <- e }})
			}()
			stopped := false
			defer func() {
				if !stopped {
					cancel()
					select {
					case err := <-done:
						if err != nil {
							t.Error(err)
						}
					case <-time.After(8 * time.Second):
						t.Error("drain")
					}
				}
			}()
			timer := time.NewTimer(20 * time.Second)
			defer timer.Stop()
			var opened, styled *app.DesktopEvent
			for opened == nil || styled == nil {
				select {
				case e := <-events:
					if e.Kind == "Failed" || e.Kind == "StyleDisabled" {
						t.Fatal("failure", e)
					}
					if e.Kind == "Opened" {
						opened = &e
					}
					if e.Kind == "Styled" {
						styled = &e
					}
				case <-timer.C:
					t.Fatal("нет подсветки")
				}
			}
			if styled.Revision != opened.Revision {
				t.Fatal("style-only изменил revision", opened, styled)
			}
			if !sampleEditor() {
				t.Fatal("sample")
			}
			time.Sleep(20 * time.Millisecond)
			if !sampleStyle(editorHandle(), uint64(strings.Index(fixture.text, fixture.token))) {
				t.Fatal("style probe")
			}
			time.Sleep(20 * time.Millisecond)
			if sampledStyle() != uint64(fixture.role) {
				t.Fatal("неверная роль", sampledStyle(), fixture.role)
			}
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != fixture.text {
				t.Fatal("подсветка изменила файл", err)
			}

			// Повтор того же LexKey не читает заново весь root и не запускает lexer.
			if !triggerAction(22) {
				t.Fatal("refresh")
			}
			cached := false
			for !cached {
				select {
				case e := <-events:
					if e.Kind == "Failed" || e.Kind == "StyleDisabled" {
						t.Fatal("cached failure", e)
					}
					cached = e.Kind == "StyledCached"
				case <-timer.C:
					t.Fatal("нет повторного использования baseline")
				}
			}
			cancel()
			select {
			case err = <-done:
				stopped = true
				if err != nil {
					t.Fatal(err)
				}
				names, readErr := os.ReadDir(filepath.Join(base, "state"))
				if readErr != nil {
					t.Fatal(readErr)
				}
				for _, name := range names {
					if strings.HasPrefix(name.Name(), "cache-") {
						t.Fatal("кэш не освобождён после подтверждённого shutdown", name.Name())
					}
				}
			case <-time.After(8 * time.Second):
				t.Fatal("drain")
			}
		})
	}
}

// TestDamagedStyleCacheDisablesColorAndKeepsEditing повреждает только производный
// artifact, проверяя локализацию ошибки, устойчивый статус и дальнейший ввод.
func TestDamagedStyleCacheDisablesColorAndKeepsEditing(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "damaged.json")
	original := "{\"n\":42}\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan app.DesktopEvent, 64)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), Startup: app.StartupOptions{Paths: []string{path}}, Observe: func(e app.DesktopEvent) { events <- e }})
	}()
	stopped := false
	defer func() {
		if !stopped {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(8 * time.Second):
				t.Error("drain")
			}
		}
	}()
	wait := func(kind string) app.DesktopEvent {
		t.Helper()
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		for {
			select {
			case e := <-events:
				if e.Kind == "Failed" {
					t.Fatal("failure", e)
				}
				if e.Kind == kind {
					return e
				}
			case <-timer.C:
				t.Fatal("timeout", kind)
			}
		}
	}
	wait("Styled")
	names, err := os.ReadDir(filepath.Join(base, "state"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, name := range names {
		if strings.HasPrefix(name.Name(), "cache-0000000000000002-") {
			if err = os.Truncate(filepath.Join(base, "state", name.Name()), 0); err != nil {
				t.Fatal(err)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("нет производного styles artifact")
	}
	if !triggerAction(22) {
		t.Fatal("retry")
	}
	wait("StyleDisabled")
	visible := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !sampleStyleDisabled() {
			t.Fatal("status probe")
		}
		time.Sleep(20 * time.Millisecond)
		if styleDisabledVisible() {
			visible = true
			break
		}
	}
	if !visible {
		t.Fatal("причина выключения цвета не осталась в статусе")
	}
	if !sampleEditor() {
		t.Fatal("editor probe")
	}
	time.Sleep(20 * time.Millisecond)
	if !typeCharacter(editorHandle(), 'x') {
		t.Fatal("type")
	}
	wait("Edited")
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != original {
		t.Fatal("цвет повредил source", err)
	}
	// Без явного нового запроса disabled не запускает бесконечный retry.
	quiet := time.NewTimer(150 * time.Millisecond)
	defer quiet.Stop()
	for {
		select {
		case e := <-events:
			if e.Kind == "Styled" || e.Kind == "StyledCached" {
				t.Fatal("автоматический повтор после отказа")
			}
		case <-quiet.C:
			goto checked
		}
	}
checked:
	cancel()
	select {
	case err = <-done:
		stopped = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("drain")
	}
}

// TestOneLexillaBaselineIsSharedAcrossFullAndWindowed проверяет повтор одного
// verified cache при смене только буферизации и точные семантические роли.
func TestOneLexillaBaselineIsSharedAcrossFullAndWindowed(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "shared.jsonl")
	text := strings.Repeat("{\"n\":42}\n", 400000)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := make(chan uint64, 1)
	events := make(chan app.DesktopEvent, 64)
	done := make(chan error, 1)
	go func() {
		done <- app.RunDesktop(ctx, application, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), WorkerExecutable: os.Getenv("UNIEDIT_TEST_WORKER"), BudgetUpdates: updates, Startup: app.StartupOptions{Paths: []string{path}}, Observe: func(e app.DesktopEvent) { events <- e }})
	}()
	stopped := false
	defer func() {
		if !stopped {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(8 * time.Second):
				t.Error("drain")
			}
		}
	}()
	// waitAll ждёт все kinds в любом порядке: ответ подсветки из кэша и событие
	// новой проекции независимы, и StyledCached может прийти раньше Projection.
	waitAll := func(kinds ...string) map[string]app.DesktopEvent {
		t.Helper()
		got := map[string]app.DesktopEvent{}
		timer := time.NewTimer(40 * time.Second)
		defer timer.Stop()
		for len(got) < len(kinds) {
			select {
			case e := <-events:
				if e.Kind == "Failed" || e.Kind == "StyleDisabled" {
					t.Fatal("failure", e)
				}
				if slices.Contains(kinds, e.Kind) {
					got[e.Kind] = e
				}
			case <-timer.C:
				t.Fatal("timeout", kinds, got)
			}
		}
		return got
	}
	first := waitAll("Styled")["Styled"]
	names := func() string {
		t.Helper()
		items, err := os.ReadDir(filepath.Join(base, "state"))
		if err != nil {
			t.Fatal(err)
		}
		var result strings.Builder
		for _, item := range items {
			if strings.HasPrefix(item.Name(), "cache-") {
				result.WriteString(item.Name())
				result.WriteByte('\n')
			}
		}
		return result.String()
	}
	before := names()
	for _, budget := range []uint64{16 << 20, 0} {
		updates <- budget
		cached := waitAll("Projection", "StyledCached")["StyledCached"]
		if cached.Revision != first.Revision {
			t.Fatal("style изменил revision")
		}
		if before != names() {
			t.Fatal("вместо повторного cache создан новый baseline")
		}
		if !sampleEditor() {
			t.Fatal("sample")
		}
		time.Sleep(20 * time.Millisecond)
		if !sampleStyle(editorHandle(), 5) {
			t.Fatal("style")
		}
		time.Sleep(20 * time.Millisecond)
		if sampledStyle() != uint64(highlight.Number) {
			t.Fatal("роль различается между режимами", sampledStyle())
		}
	}
	cancel()
	select {
	case err := <-done:
		stopped = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("drain")
	}
}
