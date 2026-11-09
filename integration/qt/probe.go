//go:build integration

// Package qtprobe содержит только test driver, не поставляется в приложении.
package qtprobe

/*
#cgo pkg-config: uniedit-ui Qt6Test
#cgo CXXFLAGS: -std=c++17 -DEXPORT_IMPORT_API= -I${SRCDIR}/../../third_party/scintilla/include -I${SRCDIR}/../../third_party/scintilla/src -I${SRCDIR}/../../third_party/scintilla/qt/ScintillaEditBase
#include <stdint.h>
#include <stdlib.h>
int ue_probe_navigation(uint64_t view,uint32_t key,uint32_t modifiers);
int ue_probe_sample_document(uint64_t view);
uint64_t ue_probe_document(void);
int ue_probe_shortcut(uint64_t view,uint32_t key);
int ue_probe_commit_ime(uint64_t view,const char *text);
int ue_probe_clipboard_matches(const char *text);
int ue_probe_clipboard_matched(void);
int ue_probe_set_clipboard(const char *text);
int ue_probe_answer_dialog(uint64_t choice,const char *text);
int ue_probe_dialog_answered(void);
int ue_probe_position(uint64_t view,uint64_t anchor,uint64_t caret,uint64_t line,uint64_t xOffset);
int ue_probe_find_dialog(const char *pattern,const char *replacement,int matchCase,int word);
int ue_probe_sample_selection(uint64_t view);
uint64_t ue_probe_anchor(void);
uint64_t ue_probe_caret(void);
int ue_probe_sample_style(uint64_t view,uint64_t offset);
uint64_t ue_probe_style(void);
int ue_probe_style_disabled(void);
int ue_probe_style_disabled_shown(void);
int ue_probe_active_editor(void);
uint64_t ue_probe_editor_handle(void);
int ue_probe_action(uint64_t id);
int ue_probe_drop_local(const char *path);
int ue_probe_sample_tabs(void);
int ue_probe_tabs(void);
int ue_probe_close_tab(int index);
int ue_probe_type(uint64_t view, uint32_t character);
int ue_probe_paint(uint64_t view);
int ue_probe_watch_start(void);
uint64_t ue_probe_max_gap_ns(void);
uint64_t ue_probe_heartbeats(void);
int ue_probe_modal(uint32_t milliseconds);
int ue_probe_modal_active(void);
*/
import "C"
import "unsafe"

func typeCharacter(view uint64, character byte) bool {
	return C.ue_probe_type(C.uint64_t(view), C.uint32_t(character)) != 0
}
func paintView(view uint64) bool          { return C.ue_probe_paint(C.uint64_t(view)) != 0 }
func watchStart() bool                    { return C.ue_probe_watch_start() != 0 }
func maxGuiGapMS() float64                { return float64(C.ue_probe_max_gap_ns()) / 1e6 }
func heartbeats() uint64                  { return uint64(C.ue_probe_heartbeats()) }
func startModal(milliseconds uint32) bool { return C.ue_probe_modal(C.uint32_t(milliseconds)) != 0 }
func modalActive() bool                   { return C.ue_probe_modal_active() != 0 }

func dropLocal(path string) bool {
	owned := C.CString(path)
	defer C.free(unsafe.Pointer(owned))
	return C.ue_probe_drop_local(owned) != 0
}
func sampleTabs() bool        { return C.ue_probe_sample_tabs() != 0 }
func tabCount() int           { return int(C.ue_probe_tabs()) }
func closeTab(index int) bool { return C.ue_probe_close_tab(C.int(index)) != 0 }

// sampleEditor и triggerAction ставят тестовые действия на Qt thread.
func sampleEditor() bool           { return C.ue_probe_active_editor() != 0 }
func editorHandle() uint64         { return uint64(C.ue_probe_editor_handle()) }
func triggerAction(id uint64) bool { return C.ue_probe_action(C.uint64_t(id)) != 0 }

// checkClipboard сравнивает только синтетическое значение внутри GUI thread.
func checkClipboard(text string) bool {
	owned := C.CString(text)
	defer C.free(unsafe.Pointer(owned))
	return C.ue_probe_clipboard_matches(owned) != 0
}
func clipboardMatches() bool { return C.ue_probe_clipboard_matched() != 0 }

// putClipboard подготавливает только синтетический clipboard acceptance fixture.
func putClipboard(text string) bool {
	owned := C.CString(text)
	defer C.free(unsafe.Pointer(owned))
	return C.ue_probe_set_clipboard(owned) != 0
}

// answerDialog выбирает ответ в настоящем nonblocking Qt диалоге теста.
func answerDialog(choice uint64, text string) bool {
	owned := C.CString(text)
	defer C.free(unsafe.Pointer(owned))
	return C.ue_probe_answer_dialog(C.uint64_t(choice), owned) != 0
}
func dialogAnswered() bool { return C.ue_probe_dialog_answered() != 0 }

// positionView имитирует выбор/scroll тестового пользователя на Qt thread.
func positionView(handle, anchor, caret, line, xOffset uint64) bool {
	return C.ue_probe_position(C.uint64_t(handle), C.uint64_t(anchor), C.uint64_t(caret), C.uint64_t(line), C.uint64_t(xOffset)) != 0
}

// findDialog вводит синтетический образец и принимает настоящий Qt диалог.
func findDialog(pattern, replacement string, matchCase, word bool) bool {
	p, r := C.CString(pattern), C.CString(replacement)
	defer C.free(unsafe.Pointer(p))
	defer C.free(unsafe.Pointer(r))
	var c, w C.int
	if matchCase {
		c = 1
	}
	if word {
		w = 1
	}
	return C.ue_probe_find_dialog(p, r, c, w) != 0
}

// sampleSelection копирует только координаты текущей Scintilla проекции.
func sampleSelection(handle uint64) bool { return C.ue_probe_sample_selection(C.uint64_t(handle)) != 0 }
func selectionCoords() (uint64, uint64) {
	return uint64(C.ue_probe_anchor()), uint64(C.ue_probe_caret())
}

// sampleStyle получает семантическую роль byte offset текущей native проекции.
func sampleStyle(handle, offset uint64) bool {
	return C.ue_probe_sample_style(C.uint64_t(handle), C.uint64_t(offset)) != 0
}
func sampledStyle() uint64 { return uint64(C.ue_probe_style()) }

// sampleStyleDisabled проверяет устойчивое сообщение о выключенном цвете.
func sampleStyleDisabled() bool  { return C.ue_probe_style_disabled() != 0 }
func styleDisabledVisible() bool { return C.ue_probe_style_disabled_shown() != 0 }

// commitIME передаёт Unicode commit настоящему QInputMethodEvent на GUI-потоке.
func commitIME(view uint64, text string) bool {
	value := C.CString(text)
	defer C.free(unsafe.Pointer(value))
	return C.ue_probe_commit_ime(C.uint64_t(view), value) != 0
}

// shortcut посылает привычное Ctrl-сочетание настоящему native виджету.
func shortcut(view uint64, key byte) bool {
	return C.ue_probe_shortcut(C.uint64_t(view), C.uint32_t(key)) != 0
}

// navigationKey передаёт Qt key/modifiers настоящему виджету на GUI thread.
func navigationKey(view uint64, key, modifiers uint32) bool {
	return C.ue_probe_navigation(C.uint64_t(view), C.uint32_t(key), C.uint32_t(modifiers)) != 0
}

// sampleNativeDocument запрашивает identity видимого, а не подготовительного буфера.
func sampleNativeDocument(view uint64) bool { return C.ue_probe_sample_document(C.uint64_t(view)) != 0 }

// nativeDocument читает уже опубликованный атомарный результат probe без QWidget I/O.
func nativeDocument() uint64 { return uint64(C.ue_probe_document()) }
