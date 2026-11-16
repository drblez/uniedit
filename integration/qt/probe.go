//go:build integration

// Package qtprobe содержит только test driver, не поставляется в приложении.
package qtprobe

/*
#cgo pkg-config: uniedit-ui Qt6Test
#cgo CXXFLAGS: -std=c++17 -DEXPORT_IMPORT_API= -I${SRCDIR}/../../third_party/scintilla/include -I${SRCDIR}/../../third_party/scintilla/src -I${SRCDIR}/../../third_party/scintilla/qt/ScintillaEditBase
#include <stdint.h>
#include <stdlib.h>
int ue_probe_theme_snapshot(const char *path);
int ue_probe_wrap_sample(uint64_t token,int width);
uint64_t ue_probe_wrap_field(int field);
int ue_probe_theme_snapshot_status();
int ue_probe_context(const char *expected);
int ue_probe_context_checked();
int ue_probe_structure(int row,int mode);
int ue_probe_structure_sample();
uint64_t ue_probe_structure_rows();
int ue_probe_structure_done();
int ue_probe_profile(const char *name,const char *key);
int ue_probe_profile_answered();
int ue_probe_line_mark(uint64_t line,const char *text,int submit);
int ue_probe_line_marked();
int ue_probe_command(const char *text);
int ue_probe_command_submitted();
int ue_probe_language(uint64_t id);
int ue_probe_language_selection();
uint64_t ue_probe_selected_language();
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
int ue_probe_cancel_external(void);
int ue_probe_stale_answer(uint64_t choice);
int ue_probe_stale_answered(void);
int ue_probe_position(uint64_t view,uint64_t anchor,uint64_t caret,uint64_t line,uint64_t xOffset);
int ue_probe_find_dialog(const char *pattern,const char *replacement,int matchCase,int word);
int ue_probe_search_dialog(const char *pattern,int scope,int all,int regexp,const char *directory);
int ue_probe_replace_dialog(const char *pattern,const char *replacement,int regexp);
int ue_probe_sample_results(void);
uint64_t ue_probe_results_count(void);
uint64_t ue_probe_results_rows(void);
uint64_t ue_probe_results_loaded(void);
int ue_probe_result_action(uint64_t id,uint64_t row,uint64_t match,int method);
int ue_probe_sample_result_row(uint64_t id,uint64_t row);
int ue_probe_result_row_ready(void);
int ue_probe_export_result(uint64_t id,uint64_t action,uint64_t first,uint64_t last);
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
int ue_probe_action_ready(uint64_t id);
int ue_probe_action_is_ready();
int ue_probe_global_scroll(uint64_t position);
int ue_probe_sample_browse();
int ue_probe_browse_click(uint64_t handle,int row,int shift);
uint64_t ue_probe_browse_handle();
uint64_t ue_probe_browse_bytes();
uint64_t ue_probe_browse_position();
int ue_probe_tab_scroll(uint64_t token,int tab,int delta);
uint64_t ue_probe_ui_finished(void);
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

// sampleWrap ставит resize/снимок активной проекции в GUI очередь.
func sampleWrap(token uint64, width int) bool {
	return C.ue_probe_wrap_sample(C.uint64_t(token), C.int(width)) != 0
}

// wrapField читает атомарную копию поля; field 0 содержит token готовности.
func wrapField(field int) uint64 { return uint64(C.ue_probe_wrap_field(C.int(field))) }

// replaceDialog заполняет общий диалог замены с явным regexp режимом.
func replaceDialog(pattern, replacement string, regexp bool) bool {
	p, r := C.CString(pattern), C.CString(replacement)
	defer C.free(unsafe.Pointer(p))
	defer C.free(unsafe.Pointer(r))
	mode := C.int(0)
	if regexp {
		mode = 1
	}
	return C.ue_probe_replace_dialog(p, r, mode) != 0
}

// exportResult передаёт действие настоящей кнопки после выбора двух row IDs.
func exportResult(id, action, first, last uint64) bool {
	return C.ue_probe_export_result(C.uint64_t(id), C.uint64_t(action), C.uint64_t(first), C.uint64_t(last)) != 0
}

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

// sampleActionReady запрашивает GUI-снимок доступности команды без её вызова.
func sampleActionReady(id uint64) bool { return C.ue_probe_action_ready(C.uint64_t(id)) != 0 }

// actionIsReady читает атомарный результат последней GUI-пробы.
func actionIsReady() bool { return C.ue_probe_action_is_ready() != 0 }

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

// cancelExternalDialog отклоняет только уведомление изменённого fixture-файла.
func cancelExternalDialog() bool { return C.ue_probe_cancel_external() != 0 }

// answerStaleDialog выбирает ответ панели результата, учитывая внешнее уведомление.
func answerStaleDialog(choice uint64) bool { return C.ue_probe_stale_answer(C.uint64_t(choice)) != 0 }

// staleDialogAnswered не принимает ответ другой панели за результат stale-панели.
func staleDialogAnswered() bool { return C.ue_probe_stale_answered() != 0 }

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

// searchDialog заполняет настоящий новый диалог и нажимает Next/All на GUI thread.
func searchDialog(pattern string, scope int, all, regexp bool, directory string) bool {
	p, d := C.CString(pattern), C.CString(directory)
	defer C.free(unsafe.Pointer(p))
	defer C.free(unsafe.Pointer(d))
	var a, r C.int
	if all {
		a = 1
	}
	if regexp {
		r = 1
	}
	return C.ue_probe_search_dialog(p, C.int(scope), a, r, d) != 0
}

// sampleResults ставит bounded снимок metadata/видимых pages на GUI thread.
func sampleResults() bool { return C.ue_probe_sample_results() != 0 }

// resultCounts читает атомарные значения последнего GUI снимка.
func resultCounts() (sets, rows, loaded uint64) {
	return uint64(C.ue_probe_results_count()), uint64(C.ue_probe_results_rows()), uint64(C.ue_probe_results_loaded())
}

// resultAction: 0 Enter, 1 double click, 2 Repeat, 3 ввод глобального номера окна.
func resultAction(id, row, match uint64, method int) bool {
	return C.ue_probe_result_action(C.uint64_t(id), C.uint64_t(row), C.uint64_t(match), C.int(method)) != 0
}

// sampleResultRow ставит проверку native preview на GUI-поток.
func sampleResultRow(id, row uint64) bool {
	return C.ue_probe_sample_result_row(C.uint64_t(id), C.uint64_t(row)) != 0
}

// resultRowReady читает только атомарный результат последней native проверки.
func resultRowReady() bool { return C.ue_probe_result_row_ready() != 0 }

// tabScrollProbe отправляет действие на GUI; token отделяет новую пробу от старой.
func tabScrollProbe(token uint64, tab, delta int) bool {
	return C.ue_probe_tab_scroll(C.uint64_t(token), C.int(tab), C.int(delta)) != 0
}

// uiProbeFinished читает token только после реального repaint выбранной вкладки.
func uiProbeFinished() uint64 { return uint64(C.ue_probe_ui_finished()) }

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

// globalScroll меняет положение настоящей нормализованной полосы Qt.
func globalScroll(value uint64) bool { return C.ue_probe_global_scroll(C.uint64_t(value)) != 0 }

// sampleBrowse снимает численные свойства показанного SourceRoot через Qt.
func sampleBrowse() bool { return C.ue_probe_sample_browse() != 0 }

// browseHandle возвращает результат последнего sampleBrowse.
func browseHandle() uint64 { return uint64(C.ue_probe_browse_handle()) }

// browseBytes возвращает объём ограниченного показанного окна.
func browseBytes() uint64 { return uint64(C.ue_probe_browse_bytes()) }

// browsePosition возвращает точный глобальный viewport offset uint64.
func browsePosition() uint64 { return uint64(C.ue_probe_browse_position()) }

// browseClick отправляет реальный mouse click, Shift расширяет логический диапазон.
func browseClick(handle uint64, row int, shift bool) bool {
	extend := C.int(0)
	if shift {
		extend = 1
	}
	return C.ue_probe_browse_click(C.uint64_t(handle), C.int(row), extend) != 0
}

// submitCommand вводит synthetic команду и нажимает настоящий Enter на Qt thread.
func submitCommand(text string) bool {
	owned := C.CString(text)
	defer C.free(unsafe.Pointer(owned))
	return C.ue_probe_command(owned) != 0
}

// commandSubmitted читает только результат постановки Enter без текста запроса.
func commandSubmitted() bool { return C.ue_probe_command_submitted() != 0 }

// markLine вводит настоящее поле исходной строки, не вызывает Go planner напрямую.
func markLine(line uint64, text string, submit bool) bool {
	value := C.CString(text)
	defer C.free(unsafe.Pointer(value))
	flag := C.int(0)
	if submit {
		flag = 1
	}
	return C.ue_probe_line_mark(C.uint64_t(line), value, flag) != 0
}

// lineFieldMarked подтверждает завершённый UI ввод.
func lineFieldMarked() bool { return C.ue_probe_line_marked() != 0 }

// chooseProfile вводит preferences в Qt диалог, не вызывает app action напрямую.
func chooseProfile(name, key string) bool {
	n := C.CString(name)
	k := C.CString(key)
	defer C.free(unsafe.Pointer(n))
	defer C.free(unsafe.Pointer(k))
	return C.ue_probe_profile(n, k) != 0
}

// profileAnswered подтверждает успешный ввод в настоящий widget.
func profileAnswered() bool { return C.ue_probe_profile_answered() != 0 }

// checkContext сравнивает fixed fixture с реальным preview соседей.
func checkContext(expected string) bool {
	p := C.CString(expected)
	defer C.free(unsafe.Pointer(p))
	return C.ue_probe_context(p) != 0
}

// contextChecked возвращает последнюю проверку GUI preview.
func contextChecked() bool { return C.ue_probe_context_checked() != 0 }

// useStructure действует через реальный QTreeView и кнопки панели.
func useStructure(row, mode int) bool { return C.ue_probe_structure(C.int(row), C.int(mode)) != 0 }

// structureDone подтверждает синтетическое действие Qt widget.
func structureDone() bool { return C.ue_probe_structure_done() != 0 }

// sampleStructure запрашивает численный bounded row count на GUI thread.
func sampleStructure() bool { return C.ue_probe_structure_sample() != 0 }

// structureRows возвращает результат последнего sample.
func structureRows() uint64 { return uint64(C.ue_probe_structure_rows()) }

// themeSnapshot ставит GUI проверку встроенного шрифта и сохраняет PNG только
// своего окна в path. Пустой путь пропускает запись, false означает отказ очереди.
func themeSnapshot(path string) bool {
	p := C.CString(path)
	defer C.free(unsafe.Pointer(p))
	return C.ue_probe_theme_snapshot(p) != 0
}

// themeSnapshotStatus возвращает 0 ожидания, 1 успеха либо -1 отказа glyph/рендера.
func themeSnapshotStatus() int { return int(C.ue_probe_theme_snapshot_status()) }

func chooseLanguage(id uint64) bool { return C.ue_probe_language(C.uint64_t(id)) != 0 }
func sampleLanguage() bool          { return C.ue_probe_language_selection() != 0 }
func currentLanguage() uint64       { return uint64(C.ue_probe_selected_language()) }
