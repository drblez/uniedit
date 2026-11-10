//go:build integration

package qtprobe

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// xmlQuery вводит запрос в реальный XML диалог с admitted transfer.
func xmlQuery(t *testing.T, h *desktopHarness, action uint64, pattern string) app.DesktopEvent {
	t.Helper()
	if !triggerAction(action) {
		t.Fatal("XML query action")
	}
	for deadline := time.Now().Add(4 * time.Second); ; {
		searchDialog(pattern, 1, true, false, "")
		time.Sleep(20 * time.Millisecond)
		if dialogAnswered() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("XML query dialog")
		}
	}
	return h.wait("XMLFound")
}

// TestXMLNativeFormatQueryAndUndo проверяет Root jobs в Full UTF-16 и Windowed UTF-8.
func TestXMLNativeFormatQueryAndUndo(t *testing.T) {
	for _, windowed := range []bool{false, true} {
		t.Run(map[bool]string{false: "FullUTF16", true: "WindowedUTF8"}[windowed], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "data.xml")
			input := `<?xml version="1.0" encoding="UTF-16"?><r  xmlns:n = "urn:n" a = 'x&amp;y'><n:x><![CDATA[x < y]]></n:x><!--keep--><?pi keep?></r>`
			encoding := document.UTF16BE
			budget := uint64(0)
			if windowed {
				encoding = document.UTF8
				budget = 96 << 20
				input = `<r  xmlns:n = "urn:n" a = 'x&amp;y'><n:x><![CDATA[x < y]]></n:x>` + strings.Repeat(`<n:i a='v'/>`, 220000) + `</r>`
			}
			encode := func(text string) []byte {
				encoder, err := source.NewEncoder(encoding, encoding == document.UTF16BE)
				if err != nil {
					t.Fatal(err)
				}
				var out bytes.Buffer
				for i := 0; i < len(text); {
					end := min(i+64<<10, len(text))
					if err = encoder.Feed(t.Context(), []byte(text[i:end]), false, func(p []byte) error { _, err := out.Write(p); return err }); err != nil {
						t.Fatal(err)
					}
					i = end
				}
				if err = encoder.Feed(t.Context(), nil, true, func(p []byte) error { _, err := out.Write(p); return err }); err != nil {
					t.Fatal(err)
				}
				return out.Bytes()
			}
			original := encode(input)
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), MaxWorkingBytes: budget, Startup: app.StartupOptions{Paths: []string{path}}})
			opened := h.wait("Opened")
			if windowed && opened.Mode != document.EditWindowed {
				t.Fatal("not Windowed", opened)
			}
			checked := h.action(qt.XMLValidateAction, "XMLChecked")
			if checked.Revision != opened.Revision {
				t.Fatal("validation changed root")
			}
			found := xmlQuery(t, h, qt.XMLAttributesAction, "x&y")
			if !found.View.Selection.Active {
				t.Fatal("attr range", found)
			}
			found = xmlQuery(t, h, qt.XMLTextAction, "x < y")
			if !found.View.Selection.Active {
				t.Fatal("text range", found)
			}
			formatted := h.action(qt.XMLFormatAction, "XMLFormatted")
			if formatted.Revision != opened.Revision+1 {
				t.Fatal("revision", formatted)
			}
			raw, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(raw, original) {
				t.Fatal("autosave", err)
			}
			h.action(qt.SaveAction, "Action")
			raw, err = os.ReadFile(path)
			want := strings.Replace(input, `<r  xmlns:n = "urn:n" a = 'x&amp;y'>`, `<r xmlns:n="urn:n" a='x&amp;y'>`, 1)
			if !windowed {
				want = strings.Replace(want, `?><r`, `?>`+"\n"+`<r`, 1)
			}
			want += "\n"
			if err != nil || !bytes.Equal(raw, encode(want)) {
				t.Fatal("semantic bytes changed", err)
			}
			h.action(qt.UndoAction, "Action")
			h.action(qt.SaveAction, "Action")
			raw, err = os.ReadFile(path)
			if err != nil || !bytes.Equal(raw, original) {
				t.Fatal("one undo", err)
			}
		})
	}
}

// TestXMLNativeUnsafeAndXXE сохраняет исходные bytes/root при любом отказе.
func TestXMLNativeUnsafeAndXXE(t *testing.T) {
	for _, input := range []string{`<r>hello<b/>tail</r>`, `<r xml:space="preserve">x</r>`, `<!DOCTYPE r SYSTEM "file:///uniedit-synthetic-private"><r/>`, `<r><p:x/></r>`} {
		t.Run(input[:min(12, len(input))], func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "bad.xml")
			if err := os.WriteFile(path, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}}})
			opened := h.wait("Opened")
			if !triggerAction(qt.XMLFormatAction) {
				t.Fatal("format")
			}
			event := commandFailure(t, h)
			if event.Revision != opened.Revision || event.StructuredLine == 0 {
				t.Fatal("partial/refusal coordinates", event)
			}
			h.action(qt.SelectAllAction, "Action")
			h.action(qt.CopyAction, "Action")
			checkClipboard(input)
			for i := 0; i < 100 && !clipboardMatches(); i++ {
				time.Sleep(10 * time.Millisecond)
			}
			if !clipboardMatches() {
				t.Fatal("partial XML")
			}
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != input {
				t.Fatal("autosave", err)
			}
		})
	}
}

// TestXMLBrowseFoldQuery проверяет display-only namespace/XML действия без WAL.
func TestXMLBrowseFoldQuery(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "browse.xml")
	input := "<r xmlns:n=\"urn:n\">\n <n:x a=\"found\">text</n:x>\n <n:y/>\n</r>\n"
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}, Browse: true}})
	opened := h.wait("BrowseOpened")
	h.action(qt.XMLValidateAction, "XMLChecked")
	folded := h.action(qt.XMLFoldAction, "XMLFolded")
	if folded.Revision != opened.Revision {
		t.Fatal("fold changed root")
	}
	found := xmlQuery(t, h, qt.XMLAttributesAction, "found")
	if found.Revision != opened.Revision {
		t.Fatal("query changed root")
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != input {
		t.Fatal("autosave", err)
	}
}

// TestXMLCancelInsideToken отменяет реальную проверку из GUI до конца CharData.
func TestXMLCancelInsideToken(t *testing.T) {
	base := localDesktopDir(t)
	path := filepath.Join(base, "cancel.xml")
	input := `<r>` + strings.Repeat("a", 2<<20) + `</r>`
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	h := startDesktop(t, app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}, Browse: true}})
	opened := h.wait("BrowseOpened")
	if !triggerAction(qt.XMLValidateAction) {
		t.Fatal("validate")
	}
	h.wait("StructuredProgress")
	started := time.Now()
	if !triggerAction(qt.CancelAction) {
		t.Fatal("cancel")
	}
	event := h.wait("Cancelled")
	if time.Since(started) > time.Second || event.Revision != opened.Revision {
		t.Fatal("late/partial XML cancel", event)
	}
	h.wait("Cancelled")
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != input {
		t.Fatal("cancel bytes", err)
	}
}
