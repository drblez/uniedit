//go:build integration

package qtprobe

import (
	"context"
	"encoding/json"
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// crashIdentity содержит только численные bindings подтверждённого seed root.
type crashIdentity struct{ Document, Revision, Root uint64 }

// crashNativeCall отправляет реальную C ABI команду, пока test-only Observe
// остановил transport poll. Это исключает гонку второго ACK consumer; production
// механизм не подменяется. Отказ/таймаут завершают helper другим кодом, не 86.
func crashNativeCall(request qt.Request, payload []byte, want qt.Status) {
	if len(payload) > 0 {
		handle, err := qt.NewPayload(payload)
		if err != nil {
			os.Exit(87)
		}
		request.Payload = handle
		defer qt.FreePayload(handle)
	}
	if application.Submit(request) != nil {
		os.Exit(88)
	}
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		event, available, err := application.Poll()
		if err != nil {
			os.Exit(89)
		}
		if available {
			if event.Payload != 0 {
				_ = qt.FreePayload(event.Payload)
			}
			if event.Kind == qt.Acknowledged && event.RequestID == request.ID {
				if event.Status != want {
					os.Exit(90)
				}
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	os.Exit(91)
}

// TestCrashProjectionFixture запускается только resilience.py на своём профиле.
// seed защищает dirty root; apply/rollback физически обрывают процесс после ACK
// частичной native загрузки; verify проверяет exact clipboard и прежнюю Undo группу.
func TestCrashProjectionFixture(t *testing.T) {
	base := os.Getenv("UNIEDIT_CRASH_PROFILE")
	stage := os.Getenv("UNIEDIT_CRASH_STAGE")
	if base == "" {
		t.Skip("controlled child fixture запускается scripts/scenarios/resilience.py")
	}
	source := filepath.Join(base, "source.txt")
	identityPath := filepath.Join(base, "identity.json")
	options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{}}
	const original = "original\n"
	const protected = "protected-dirty\n"
	switch stage {
	case "seed":
		options.Startup.Paths = []string{source}
		h := startDesktop(t, options)
		h.wait("Opened")
		h.action(qt.SelectAllAction, "Action")
		putClipboard(protected)
		time.Sleep(20 * time.Millisecond)
		if !triggerAction(qt.PasteAction) {
			t.Fatal("paste")
		}
		event := h.wait("Edited")
		h.stop() // State WAL Sync + checkpoint/registry durable до отдельного crash process.
		data, _ := json.Marshal(crashIdentity{uint64(event.DocumentID), uint64(event.Revision), uint64(event.View.RootID)})
		if err := os.WriteFile(identityPath, data, 0600); err != nil {
			t.Fatal(err)
		}
	case "apply", "rollback":
		var identity crashIdentity
		data, err := os.ReadFile(identityPath)
		if err != nil || json.Unmarshal(data, &identity) != nil {
			t.Fatal(err)
		}
		options.WorkerExecutable = os.Getenv("UNIEDIT_TEST_WORKER")
		options.Observe = func(event app.DesktopEvent) {
			if event.Kind != "Restored" {
				return
			}
			// Callback намеренно не возвращается: только этот helper poll-ит ACK команд
			// контролируемого crash, QApplication продолжает исполнять product bridge.
			if !sampleEditor() {
				os.Exit(92)
			}
			time.Sleep(20 * time.Millisecond)
			handle := editorHandle()
			if handle == 0 {
				os.Exit(93)
			}
			request := qt.Request{ID: 1 << 62, Kind: qt.CaptureViewCommand, View: qt.Handle(handle), DocumentID: identity.Document, ExpectedRevision: identity.Revision, WindowGeneration: 3}
			crashNativeCall(request, nil, qt.OK)
			request.ID++
			request.Kind = qt.BeginProjectionCommand
			request.WindowGeneration = 4
			request.Flags = qt.WindowedProjection
			request.Arg0 = identity.Root
			request.Arg1 = uint64(len(protected))
			crashNativeCall(request, nil, qt.OK)
			request.ID++
			request.Kind = qt.AppendProjectionCommand
			request.Flags = 0
			request.Arg0 = 0
			request.Arg1 = 0
			if stage == "rollback" {
				crashNativeCall(request, []byte{0xff}, qt.Invalid)
				request.ID++
				request.Kind = qt.BeginProjectionCommand
				request.WindowGeneration = 5
				request.Flags = qt.WindowedProjection
				request.Arg0 = identity.Root
				request.Arg1 = uint64(len(protected))
				crashNativeCall(request, nil, qt.OK)
				request.ID++
				request.Kind = qt.AppendProjectionCommand
				request.Flags = 0
				request.Arg0 = 0
				request.Arg1 = 0
			}
			crashNativeCall(request, []byte("partial"), qt.OK)
			fmt.Println("NATIVE_CRASH_POINT=" + stage)
			os.Exit(86)
		}
		if err = app.RunDesktop(context.Background(), application, options); err != nil {
			t.Fatal(err)
		}
		t.Fatal("crash point was not reached")
	case "verify":
		started := time.Now()
		h := startDesktop(t, options)
		h.wait("Restored")
		elapsed := time.Since(started)
		copiedText(t, h, protected)
		h.action(qt.UndoAction, "Action")
		copiedText(t, h, original)
		if elapsed > 5*time.Second {
			t.Fatal("small fixture recovery >5s", elapsed)
		}
		raw, err := os.ReadFile(source)
		if err != nil || string(raw) != original {
			t.Fatal("crash overwrote source", err)
		}
		t.Logf("RECOVERY_MEASUREMENT={\"seconds\":%.6f,\"protected_bytes\":%d,\"undo_exact\":true}", elapsed.Seconds(), len(protected))
	default:
		t.Fatal("invalid controlled stage")
	}
}
