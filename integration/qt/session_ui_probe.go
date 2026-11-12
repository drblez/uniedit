//go:build integration

package qtprobe

/*
int ue_session_ui_read(void);
int ue_session_ui_state(void);
int ue_session_ui_f2(void);
int ue_session_ui_select_title(const char *text);
int ue_session_ui_selected(void);
#include <stdlib.h>
#include <stdint.h>
int ue_session_details_read(void);
int64_t ue_session_detail(int i);
int ue_session_layout_change(void);
int ue_session_search_options(int change);
uint64_t ue_session_search_hash(void);
*/
import "C"
import "unsafe"

// sessionUIRead ставит снимок пользовательских переключателей в GUI очередь.
func sessionUIRead() bool { return C.ue_session_ui_read() != 0 }

// sessionUIState возвращает bitmap либо -1 до обработки GUI запроса.
func sessionUIState() int { return int(C.ue_session_ui_state()) }

// sessionUIF2 доставляет настоящую F2, не вызывая владельца профиля напрямую.
func sessionUIF2() bool { return C.ue_session_ui_f2() != 0 }

// sessionUISelectTitle выбирает синтетический файл через настоящее Qt tab widget.
func sessionUISelectTitle(title string) bool {
	text := C.CString(title)
	defer C.free(unsafe.Pointer(text))
	return C.ue_session_ui_select_title(text) != 0
}

// sessionUISelected сообщает результат последнего GUI выбора вкладки.
func sessionUISelected() int { return int(C.ue_session_ui_selected()) }

// sessionDetailsRead ставит снимок геометрии/режимов/каретки в GUI очередь.
func sessionDetailsRead() bool { return C.ue_session_details_read() != 0 }

// sessionDetail читает атомарное поле последнего снимка.
func sessionDetail(i int) int64 { return int64(C.ue_session_detail(C.int(i))) }

// sessionLayoutChange меняет реальные размер, расположение панелей и порядок вкладок.
func sessionLayoutChange() bool { return C.ue_session_layout_change() != 0 }

// sessionSearchOptions изменяет или читает все опции настоящего диалога поиска.
func sessionSearchOptions(change bool) bool {
	v := 0
	if change {
		v = 1
	}
	return C.ue_session_search_options(C.int(v)) != 0
}

// sessionSearchHash возвращает hash проверяемых опций после готовности диалога.
func sessionSearchHash() uint64 { return uint64(C.ue_session_search_hash()) }
