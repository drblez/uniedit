#ifndef UNIEDIT_UI_BRIDGE_H
#define UNIEDIT_UI_BRIDGE_H

#include <stdint.h>

#ifdef __cplusplus
#define UE_NOEXCEPT noexcept
extern "C" {
#else
#define UE_NOEXCEPT
#endif

enum {
    UE_ABI_MAJOR = 1,
    UE_ABI_MINOR = 5,
    UE_MAX_PAYLOAD_BYTES = 256 * 1024,
    UE_QUEUE_CAPACITY = 4
};
typedef uint64_t ue_handle;
typedef enum ue_status {
    UE_OK = 0,
    UE_INVALID = 1,
    UE_ABI_MISMATCH = 2,
    UE_WRONG_THREAD = 3,
    UE_STALE_HANDLE = 4,
    UE_STALE_REVISION = 5,
    UE_BUSY = 6,
    UE_RESOURCE = 7,
    UE_EXCEPTION = 8,
    UE_EMPTY = 9
} ue_status;
typedef enum ue_command_kind {
    UE_CMD_BARRIER = 1,
    UE_CMD_CREATE_EDITOR = 2,
    UE_CMD_BEGIN_PROJECTION = 3,
    UE_CMD_APPEND_PROJECTION = 4,
    UE_CMD_FINISH_PROJECTION = 5,
    UE_CMD_SET_SELECTION = 6,
    UE_CMD_RETAIN_VIEW = 7,
    UE_CMD_RELEASE_VIEW = 8,
    UE_CMD_DISPOSE_VIEW = 9,
    UE_CMD_SHOW_VIEW = 10,
    UE_CMD_SET_INPUT = 11,
    UE_CMD_RESOLVE_EDIT = 12,
    UE_CMD_CREATE_BROWSE = 13,
    UE_CMD_BEGIN_PAGE = 14,
    UE_CMD_APPEND_FRAGMENT = 15,
    UE_CMD_FINISH_PAGE = 16,
    UE_CMD_ACCEPT_EDIT = 17,
    UE_CMD_SET_TAB_STATE = 18,
    UE_CMD_GLOBAL_ACTIONS = 19,
    UE_CMD_OPEN_DIALOG = 20,
    UE_CMD_NOTICE = 21,
    UE_CMD_OPEN_PATH_DONE = 22,
    UE_CMD_CANCEL_OPEN = 23,
    UE_CMD_PASTE = 24,            /**< Начать native streaming clipboard proposal. */
    UE_CMD_CLIPBOARD_BEGIN = 25,  /**< Зарезервировать полный clipboard draft после admission. */
    UE_CMD_CLIPBOARD_CHUNK = 26,  /**< Добавить UTF-8 chunk в draft по ожидаемому offset. */
    UE_CMD_CLIPBOARD_COMMIT = 27, /**< Опубликовать только полный и корректный draft. */
    UE_CMD_CLIPBOARD_ABORT = 28,  /**< Освободить draft без изменения clipboard. */
    UE_CMD_CAPTURE_VIEW = 29,     /**< Вернуть owned LE anchor/caret/viewport/xOffset. */
    UE_CMD_SCROLL_VIEW = 30,      /**< Восстановить локальный viewport и horizontal offset. */
    UE_CMD_EDIT_DATA_DONE = 31,   /**< Вернуть кредит последней записанной Data порции. */
    UE_CMD_SWAP_VIEW = 32,        /**< Заменить прежний вид готовой проекцией. */
    UE_CMD_NAVIGATE_LOCAL = 33,   /**< Выполнить навигацию и вернуть owned snapshot. */
    UE_CMD_DIALOG = 34,           /**< Открыть неблокирующий диалог с correlation token. */
    UE_CMD_STYLE_PALETTE = 36,    /**< Палитра общих ролей и сброс прежнего цвета. */
    UE_CMD_STYLE_ROLES = 37,      /**< Порция семантических ролей, arg0=локальный offset. */
    UE_CMD_STYLE_FOLDS = 38,      /**< Порция fold levels, arg0=первая локальная строка. */
    UE_CMD_APPEND_FRAGMENTS = 39, /**< Пакет [uint32 size, fragment] в одном payload. */
    UE_CMD_FINISH_PROJECTION_STATE = 40, /**< Атомарный Finish + LE позиции; arg0 — допуск ввода. */
    UE_CMD_CANCEL_DIALOG = 35            /**< Закрыть диалог с результатом Cancel. */
} ue_command_kind;
typedef enum ue_event_kind {
    UE_EVENT_ACK = 1,
    UE_EVENT_ACTION = 2,
    UE_EVENT_EDIT_BEGIN = 3,
    UE_EVENT_EDIT_DATA = 4,
    UE_EVENT_EDIT_END = 5,
    UE_EVENT_OPEN_PATH = 6,
    UE_EVENT_DIALOG = 7 /**< Ответ на UE_CMD_DIALOG: arg0=вид, arg1=выбор. */
} ue_event_kind;
typedef enum ue_projection { UE_FULL = 1, UE_WINDOWED = 2 } ue_projection;
typedef enum ue_action {
    UE_ACTION_SELECT_ALL = 1,
    UE_ACTION_UNDO = 2,
    UE_ACTION_REDO = 3,
    UE_ACTION_SAVE = 4,
    UE_ACTION_COMMAND = 5,
    UE_ACTION_CLOSE = 6,
    UE_ACTION_NEXT_PAGE = 7,
    UE_ACTION_PREVIOUS_PAGE = 8,
    UE_ACTION_NEW = 9,
    UE_ACTION_OPEN = 10,
    UE_ACTION_SAVE_AS = 11,
    UE_ACTION_COPY = 12,
    UE_ACTION_CUT = 13,
    UE_ACTION_PASTE = 14,
    UE_ACTION_FIND = 15,
    UE_ACTION_FIND_NEXT = 16,
    UE_ACTION_REPLACE = 17,
    UE_ACTION_CLOSE_TAB = 18,
    UE_ACTION_NAVIGATE = 19,      /**< Навигация Windowed по логическому root. */
    UE_ACTION_OPEN_ENCODING = 21, /**< Явный выбор кодировки перед открытием. */
    UE_ACTION_HIGHLIGHT = 22,     /**< Явный повтор/выключение подсветки после отказа. */
    UE_ACTION_CANCEL = 20         /**< Отмена текущей операции без завершения приложения. */
} ue_action;

typedef struct ue_abi_info {
    uint32_t size, major, minor, request_bytes, event_bytes, handle_bytes, max_payload_bytes,
        queue_capacity;
} ue_abi_info;
typedef struct ue_request {
    uint32_t size, major, kind, flags;
    uint64_t request_id, view_handle, document_id, expected_revision, window_generation,
        payload_handle, arg0, arg1;
} ue_request;
typedef struct ue_event {
    uint32_t size, major, kind, status;
    uint64_t sequence, request_id, view_handle, document_id, revision, window_generation,
        payload_handle, arg0, arg1;
} ue_event;

ue_status ue_query_abi(ue_abi_info *info) UE_NOEXCEPT;
ue_status ue_payload_create(const uint8_t *bytes, uint64_t length, ue_handle *out) UE_NOEXCEPT;
ue_status ue_payload_read(ue_handle payload, uint64_t offset, uint8_t *out, uint64_t capacity,
                          uint64_t *written) UE_NOEXCEPT;
ue_status ue_payload_free(ue_handle payload) UE_NOEXCEPT;

// QApplication создаётся/выполняется/освобождается на закреплённом GUI-потоке.
// Если QApplication уже принадлежит native harness, его владение не забирается.
ue_status ue_app_create(uint32_t major, ue_handle *out) UE_NOEXCEPT;
ue_status ue_app_exec(ue_handle application, int32_t *exit_code) UE_NOEXCEPT;
ue_status ue_app_show(ue_handle application) UE_NOEXCEPT;
ue_status ue_app_quit(ue_handle application) UE_NOEXCEPT;
ue_status ue_app_dispose(ue_handle application) UE_NOEXCEPT;

// Submit копирует header и принадлежащий C++ payload до возврата; queued
// delivery. Poll/payload-функции не обращаются к QWidget и допустимы вне
// GUI-потока.
ue_status ue_submit(ue_handle application, const ue_request *request) UE_NOEXCEPT;
ue_status ue_poll_event(ue_handle application, ue_event *event) UE_NOEXCEPT;

#ifdef __cplusplus
}
#endif
#endif
