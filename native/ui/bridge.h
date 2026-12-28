#ifndef UNIEDIT_UI_BRIDGE_H
#define UNIEDIT_UI_BRIDGE_H

#include <stdint.h>

#ifdef __cplusplus
#define UE_NOEXCEPT noexcept
extern "C" {
#else
#define UE_NOEXCEPT
#endif

/** UE_ABI_MAJOR/MINOR задают версию wire layout/команд. UE_SELECTION_REVEAL
 * разрешает раскрыть исходные строки. UE_MAX_PAYLOAD_BYTES ограничивает одну
 * порцию 256 КиБ, UE_QUEUE_CAPACITY — pending+непрочитанные события четырьмя. */
enum {
    UE_ABI_MAJOR = 1,
    UE_ABI_MINOR = 23,
    /** SetSelection: явно раскрыть исходные строки выбранного диапазона. */
    UE_SELECTION_REVEAL = 1,
    UE_MAX_PAYLOAD_BYTES = 256 * 1024, /**< максимум одного owned C++ payload, 256 КиБ, не размер документа. */
    UE_QUEUE_CAPACITY = 4 /**< максимум accepted pending команд и ещё не прочитанных событий вместе, четыре. */
};
/** Opaque uint64 capability, ноль недопустим; не адрес QWidget либо Go объекта. */
typedef uint64_t ue_handle;
/** Закрытые статусы: OK успех, INVALID параметры, ABI_MISMATCH схема,
 * WRONG_THREAD GUI поток, STALE_HANDLE capability, STALE_REVISION версия,
 * BUSY backpressure, RESOURCE память, EXCEPTION внутренний отказ, EMPTY poll. */
typedef enum ue_status {
    UE_OK = 0, /**< синхронный ABI вызов принят; результат queued команды подтверждается отдельным ACK. */
    UE_INVALID = 1, /**< неверные параметры/схема без разрешения публиковать частичный результат. */
    UE_ABI_MISMATCH = 2, /**< несовместимая версия или размеры ABI структур. */
    UE_WRONG_THREAD = 3, /**< вызов требует исходный закреплённый GUI поток. */
    UE_STALE_HANDLE = 4, /**< opaque handle отсутствует или уже освобождён. */
    UE_STALE_REVISION = 5, /**< binding root/revision/window/sequence не совпадает с показанной версией. */
    UE_BUSY = 6, /**< bounded queue или lifecycle сейчас не допускает действие; запрос не принят. */
    UE_RESOURCE = 7, /**< отказ памяти/ограниченного native ресурса без C++ исключения наружу. */
    UE_EXCEPTION = 8, /**< перехвачено внутреннее C++ исключение. */
    UE_EMPTY = 9 /**< в очереди пока нет событий; это не ошибка приложения. */
} ue_status;
/** Команды bounded native queue. Привязку и payload каждой команды описывает
 * contracts/bridge-worker.md; приём Submit отделён от ACK фактического исполнения. */
typedef enum ue_command_kind {
    UE_CMD_BARRIER = 1, /**< проверяет round-trip очереди; не изменяет документ. */
    UE_CMD_CREATE_EDITOR = 2, /**< создаёт управляемую Scintilla проекцию после допуска памяти. */
    UE_CMD_BEGIN_PROJECTION = 3, /**< готовит новый Full/Windowed draft, сохраняя прежний видимый кадр. */
    UE_CMD_APPEND_PROJECTION = 4, /**< добавляет очередную порцию байтов проекции в projection draft; недопустимые байты Scintilla показывает блоками xHH. */
    UE_CMD_FINISH_PROJECTION = 5, /**< завершает и публикует полный проверенный draft проекции. */
    UE_CMD_SET_SELECTION = 6, /**< устанавливает локальные UTF-8 anchor/caret без текстовой правки. */
    UE_CMD_RETAIN_VIEW = 7, /**< удерживает дополнительную ссылку на native view. */
    UE_CMD_RELEASE_VIEW = 8, /**< снимает ссылку и уничтожает view после последней. */
    UE_CMD_DISPOSE_VIEW = 9, /**< уничтожает view лишь при единственной оставшейся ссылке. */
    UE_CMD_SHOW_VIEW = 10, /**< активирует существующий готовый view во вкладке. */
    UE_CMD_SET_INPUT = 11, /**< задаёт допуск native ввода без изменения логического root. */
    UE_CMD_RESOLVE_EDIT = 12, /**< заканчивает отклонённое native proposal и требует восстановления проекции. */
    UE_CMD_CREATE_BROWSE = 13, /**< создаёт SourceRoot Browse view без полной копии текста. */
    UE_CMD_BEGIN_PAGE = 14, /**< начинает bounded Browse страницу, сохраняя прежний кадр до Finish. */
    UE_CMD_APPEND_FRAGMENT = 15, /**< добавляет один горизонтальный фрагмент Browse с исходной строкой. */
    UE_CMD_FINISH_PAGE = 16, /**< публикует готовую Browse страницу без изменения источника. */
    UE_CMD_ACCEPT_EDIT = 17, /**< принимает подтверждённый Go Commit и обновляет native revision/window binding. */
    UE_CMD_SET_TAB_STATE = 18, /**< обновляет metadata/dirty/имя вкладки без правки текста. */
    UE_CMD_GLOBAL_ACTIONS = 19, /**< обновляет доступность глобальных действий по состоянию Go. */
    UE_CMD_OPEN_DIALOG = 20, /**< открывает диалог выбора файла, результат проходит общий маршрут OpenPath. */
    UE_CMD_NOTICE = 21, /**< показывает безопасный UTF-8 статус без замены текста документа. */
    UE_CMD_OPEN_PATH_DONE = 22, /**< подтверждает обработку очередного пути открытия. */
    UE_CMD_CANCEL_OPEN = 23, /**< отменяет текущий transfer путей открытия. */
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
    UE_CMD_STYLE_PALETTE = 36,    /**< Палитра и сброс цвета; arg1 — идентификатор языка. */
    UE_CMD_STYLE_ROLES = 37,      /**< Порция ролей; arg0 — смещение, arg1 — идентификатор языка. */
    UE_CMD_STYLE_FOLDS = 38,      /**< Уровни свёртки; arg0 — первая строка, arg1 — идентификатор языка. */
    UE_CMD_APPEND_FRAGMENTS = 39, /**< Пакет [uint32 size, fragment] в одном payload. */
    UE_CMD_FINISH_PROJECTION_STATE = 40, /**< Атомарный Finish + LE позиции; arg0 — допуск ввода. */
    UE_CMD_RESULTS_STATE = 41, /**< Metadata независимого набора, LE schema 1. */
    UE_CMD_RESULTS_PAGE = 42, /**< Bounded preview page, без полного массива items. */
    UE_CMD_RESULTS_CLOSE = 43, /**< Освободить native набор после решения Go. */
    UE_CMD_SEARCH_DIALOG = 44, /**< Открыть scope/query dialog; arg1 — объём UTF-8 выделения для поля запроса, payload — его первая порция; flags=1 — следующая порция, arg0 токен, arg1 offset. */
    UE_CMD_SEARCH_GRANT = 45, /**< Допуск query transfer: arg0 token, arg1 RAM bytes. */
    UE_CMD_SEARCH_READ = 46, /**< Порция UTF-8 query: arg0 token, arg1 UTF-16 cursor. */
    UE_CMD_SEARCH_RESOLVE = 47, /**< Query done/retry/cancel после admitted transfer. */
    UE_CMD_REPLACEMENT_READ = 48, /**< Порция replacement: token/UTF-16 cursor. */
    UE_CMD_FILTER_SWAP = 52, /**< Удержать прежний native-буфер и показать проекцию. */
    UE_CMD_COLUMNS = 55, /**< arg0 show, arg1 unknown fragment origin, без изменения текста. */
    UE_CMD_COMMAND_TOGGLE = 56, /**< Переключить Command ===> поле. */
    UE_CMD_COMMAND_GRANT = 57, /**< arg0 token, arg1 admitted bytes. */
    UE_CMD_COMMAND_READ = 58, /**< arg0 token, arg1 UTF-16 cursor; ACK next/done. */
    UE_CMD_LINE_TOGGLE = 61, /**< Показать/скрыть поле строковых команд. */
    UE_CMD_LINE_GRANT = 62, /**< Token/aggregate credit до batch materialize. */
    UE_CMD_LINE_READ = 63, /**< Token/byte cursor, ACK bounded UTF-8 chunk. */
    UE_CMD_LINE_RESOLVE = 64, /**< Token/outcome, безопасный статус. */
    UE_CMD_LINE_ROWS = 65, /**< Binding, arg0 clear/append, LE offset/source line pairs. */
    UE_CMD_STRUCTURE_PAGE = 69, /**< Bounded lazy tree/XPath schema 1 page. */
    UE_CMD_STRUCTURE_CLEAR = 70, /**< Clear Qt tree cache before Go admission release. */
    UE_CMD_WRAP = 71, /**< Перенос вкладки: arg0=0/1, остальные args/payload пусты. */
    UE_CMD_ZOOM = 72, /**< Масштаб Scintilla: arg0=zoom+100 (0..200), остальные args/payload пусты. */
    UE_CMD_ACTIVATE_WINDOW = 73, /**< Поднять существующее окно; binding, flags, args и payload пусты. */
    UE_CMD_UPDATE_RESULT = 74, /**< Показать результат проверки обновлений; arg0 — ue_update_status. */
    UE_CMD_RESULT_CONTEXT = 68, /**< Bounded JSON context preview, checked set identity. */
    UE_CMD_PROFILE = 67, /**< UI settings, arg0=validate/apply/snapshot; snapshot arg1=tab offset. */
    UE_CMD_LINE_CLEAR = 66, /**< Очистить session marks после drain. */
    UE_CMD_COMMAND_CLEAR = 60, /**< Очистить только session input/history после drain. */
    UE_CMD_COMMAND_RESOLVE = 59, /**< arg0 token, arg1 outcome; безопасный статус. */
    UE_CMD_LINE_LABELS = 54, /**< LE пары local UTF-8 offset / исходный номер строки. */
    UE_CMD_FILTER_RESTORE = 53, /**< Вернуть удержанный вид без пересоздания буфера. */
    UE_CMD_BROWSE_STATE = 51, /**< Follow/автопрокрутка, безопасный UTF-8 статус. */
    UE_CMD_NAVIGATION_STATE = 50, /**< total/position raw uint64; payload normalized uint64, flags=show. */
    UE_CMD_INPUT_ADMISSION = 49, /**< arg0 0/1; ACK arg0 — прежний допуск. */
    UE_CMD_CANCEL_DIALOG = 35            /**< Закрыть диалог с результатом Cancel. */
} ue_command_kind;
/** События ACK/действия/ввод/диалоги/наборы/дерево; numeric binding и owned
 * payload_handle не передают Go/C++ pointers. Caller освобождает каждый payload. */
typedef enum ue_event_kind {
    UE_EVENT_ACK = 1, /**< событие результата исполнения команды с исходным RequestID. */
    UE_EVENT_ACTION = 2, /**< передаёт числовое пользовательское действие, не команду ОС. */
    UE_EVENT_EDIT_BEGIN = 3, /**< начало предложения правки с local range/group/sequence. */
    UE_EVENT_EDIT_DATA = 4, /**< следующая bounded порция UTF-8 native ввода. */
    UE_EVENT_EDIT_END = 5, /**< окончание native proposal; Commit в Go подтверждается отдельно. */
    UE_EVENT_OPEN_PATH = 6, /**< передаёт один выбранный/перетащенный/CLI путь в общий обработчик Go. */
    UE_EVENT_DIALOG = 7, /**< Ответ на UE_CMD_DIALOG: arg0=вид, arg1=выбор. */
    UE_EVENT_RESULTS = 8, /**< Opaque set ID/generation/sequence; Page request_id=count≤128. */
    UE_EVENT_STRUCTURE = 12, /**< Numeric Doc/revision/generation/node/action/first. */
    UE_EVENT_LINE_COMMAND = 11, /**< Token, upper bytes, marks count; binding текущего root. */
    UE_EVENT_COMMAND = 10, /**< request_id token, arg0 UTF-8 upper, arg1 native blocks. */
    UE_EVENT_SEARCH_QUERY = 9, /**< request_id token, arg0 0 Cancel/1 Budget, arg1 UTF-8 upper. */
    UE_EVENT_PANEL_STATE = 13, /**< payload — JSON запомненных значений панелей для профиля. */
    UE_EVENT_CHECK_UPDATE = 14, /**< Пользователь запросил проверку обновлений. */
    UE_EVENT_INSTALL_UPDATE = 15 /**< Пользователь подтвердил скачивание и установку. */
} ue_event_kind;
/** Для UE_UPDATE_AVAILABLE payload содержит проверенный тег выпуска. */
typedef enum ue_update_status {
    UE_UPDATE_CURRENT = 0,
    UE_UPDATE_AVAILABLE = 1,
    UE_UPDATE_UNAVAILABLE = 2,
    UE_UPDATE_DOWNLOAD_FAILED = 3
} ue_update_status;
/** Results event arg0; arg1 — глобальный ordinal для Page/Navigate. */
typedef enum ue_results_action {
    UE_RESULTS_PAGE = 1, /**< запрашивает bounded окно preview независимого набора. */
    UE_RESULTS_REPEAT = 2, /**< повторяет запрос новым независимым набором. */
    UE_RESULTS_CLOSE = 3, /**< запрашивает закрытие набора после освобождения его владельцев. */
    UE_RESULTS_NAVIGATE = 4, /**< переходит к точному совпадению проверенной версии источника. */
    UE_RESULTS_EXPORT_ALL = 5, /**< Весь подтверждённый префикс. */
    UE_RESULTS_EXPORT_SELECTED = 6, /**< Payload: LE uint64 row IDs выбранных строк. */
    UE_RESULTS_COPY = 7, /**< Выбранные строки, либо весь набор при пустом выборе. */
    UE_RESULTS_RECOVER = 8, /**< Предложить продолжение/отказ от сохранённых экспортов. */
    UE_RESULTS_EXPORT_RANGE = 9, /**< arg1=first, request_id=count, оба uint64. */
    UE_RESULTS_FILTER = 11, /**< Новый derived набор, не source search. */
    UE_RESULTS_NEIGHBOURS = 12, /**< Два соседа выбранной строки. */
    UE_RESULTS_COPY_RANGE = 10 /**< Тот же выбор без ограничения native окном. */
} ue_results_action;
/** UE_FULL отображает весь root; UE_WINDOWED — рабочее окно общей Go модели/истории. */
typedef enum ue_projection { UE_FULL = 1, UE_WINDOWED = 2 } ue_projection;
/** Числовые действия меню/клавиш передаются Go; не исполняют shell команды
 * и не ограничивают logical scope размером native окна. */
typedef enum ue_action {
    UE_ACTION_SELECT_ALL = 1, /**< выделяет весь root, не только native окно. */
    UE_ACTION_UNDO = 2, /**< отменяет одну группу общей истории Go. */
    UE_ACTION_REDO = 3, /**< повторяет одну группу общей истории Go. */
    UE_ACTION_SAVE = 4, /**< сохраняет весь текущий logical root явным действием. */
    UE_ACTION_COMMAND = 5, /**< показывает поле текстовых команд редактора с закрытой грамматикой. */
    UE_ACTION_CLOSE = 6, /**< запрашивает закрытие приложения с сохранением/защитой dirty документов. */
    UE_ACTION_NEXT_PAGE = 7, /**< переходит к следующему рабочему окну без очистки прежнего кадра. */
    UE_ACTION_PREVIOUS_PAGE = 8, /**< переходит к предыдущему окну того же документа. */
    UE_ACTION_NEW = 9, /**< создаёт новый логический документ. */
    UE_ACTION_OPEN = 10, /**< запрашивает открытие файла общим обработчиком. */
    UE_ACTION_SAVE_AS = 11, /**< сохраняет отдельное назначение с новым source binding после успеха. */
    UE_ACTION_COPY = 12, /**< копирует логическое выделение, включая участки вне рабочего окна. */
    UE_ACTION_CUT = 13, /**< удаляет выделение лишь после успешного копирования. */
    UE_ACTION_PASTE = 14, /**< передаёт streaming clipboard proposal одной группе Go истории. */
    UE_ACTION_FIND = 15, /**< открывает поиск текущего документа. */
    UE_ACTION_FIND_NEXT = 16, /**< находит следующее совпадение полного логического документа. */
    UE_ACTION_REPLACE = 17, /**< открывает явную замену с общей отменяемой транзакцией. */
    UE_ACTION_CLOSE_TAB = 18, /**< закрывает вкладку после решения о dirty тексте. */
    UE_ACTION_NAVIGATE = 19,      /**< Навигация Windowed по логическому root. */
    UE_ACTION_OPEN_ENCODING = 21, /**< Явный выбор кодировки перед открытием. */
    UE_ACTION_HIGHLIGHT = 22,     /**< Явный повтор/выключение подсветки после отказа. */
    UE_ACTION_FIND_FILES = 23,    /**< Дисковый полный поиск, доступен без документа. */
    UE_ACTION_JSON_TREE = 52, /**< открывает ленивое дерево текущего JSON root. */
    UE_ACTION_XML_TREE = 53, /**< открывает ленивое дерево XML с expanded namespace names. */
    UE_ACTION_STRUCTURE_CURSOR = 54, /**< находит узел текущего логического курсора без правки. */
    UE_ACTION_XPATH = 55, /**< запрашивает XPath по текущему immutable XML snapshot. */
    UE_ACTION_PROFILE = 51, /**< Профиль и сочетания клавиш. */
    UE_ACTION_LINE_COMMANDS = 50, /**< Включить поле слева от номера исходной строки. */
    UE_ACTION_XML_VALIDATE = 45, /**< Структурная проверка XML без внешних ресурсов. */
    UE_ACTION_XML_FORMAT = 46, /**< Консервативный XML формат одной транзакцией. */
    UE_ACTION_XML_TEXT = 47, /**< Поиск decoded XML текста. */
    UE_ACTION_XML_ATTRIBUTES = 48, /**< Поиск значений XML атрибутов. */
    UE_ACTION_XML_FOLD = 49, /**< Сворачивание исходного XML элемента. */
    UE_ACTION_FOLD_BLOCK = 43, /**< Скрыть внутренние исходные строки выбранного блока. */
    UE_ACTION_UNFOLD_ALL = 44, /**< Раскрыть строки со сбросом фильтров. */
    UE_ACTION_JSON_VALIDATE = 37, /**< Проверить весь JSON. */
    UE_ACTION_JSON_FORMAT = 38, /**< Форматировать JSON одной транзакцией. */
    UE_ACTION_JSON_KEYS = 39, /**< Буквальный поиск только в ключах JSON. */
    UE_ACTION_JSON_VALUES = 40, /**< Буквальный поиск только в значениях JSON. */
    UE_ACTION_JSONL_VALIDATE = 41, /**< Проверить физические записи JSONL. */
    UE_ACTION_JSONL_FORMAT = 42, /**< Форматировать JSONL по записи на строку. */
    UE_ACTION_ONLY = 33, /**< Добавить буквальный фильтр полного root. */
    UE_ACTION_CONTEXT = 34, /**< Неотрицательный контекст опорных строк. */
    UE_ACTION_EXCLUDE = 35, /**< Исключить совпадения frozen visible области. */
    UE_ACTION_RESET_FILTER = 36, /**< Снять все ограничения видимости. */
    UE_ACTION_SELECT_POSITION = 32, /**< arg1 cursor uint32 + viewport uint31 + Shift bit63. */
    UE_ACTION_BUILD_INDEX = 31, /**< Явное построение необязательного индекса. */
    UE_ACTION_OPEN_BROWSE = 27, /**< Открыть SourceRoot без подготовки Edit. */
    UE_ACTION_FOLLOW = 28, /**< Независимое включение/выключение наблюдения. */
    UE_ACTION_AUTOSCROLL = 29, /**< Автопрокрутка: arg1=0 toggle, 1 on, 2 pause при ручном исследовании. */
    UE_ACTION_PREPARE_EDIT = 30, /**< Явная подготовка защищённого Edit из Browse. */
    UE_ACTION_GOTO_LINE = 25, /**< Переход к исходной строке uint64. */
    UE_ACTION_SEEK = 26, /**< arg1 — нормализованный offset 0..1000000. */
    UE_ACTION_EXPORT_RECOVERY = 24, /**< Незавершённые экспорты независимо от вкладок. */
    UE_ACTION_SHOW_LOG = 56, /**< Открыть журнал редактора в просмотре, доступно без документа. */
    UE_ACTION_WRAP = 57, /**< Переключить визуальный перенос текущей вкладки. */
    UE_ACTION_RUN_SCRIPT = 58, /**< Явно выбрать и выполнить локальный Lua над текущим документом. */
    UE_ACTION_BASE64_ENCODE = 59, /**< Lua Base64: выделение либо весь документ, одна Undo-группа. */
    UE_ACTION_BASE64_DECODE = 60, /**< Lua Base64 decode без частичной публикации ошибочного ввода. */
    UE_ACTION_BASE64_URL_ENCODE = 61, /**< Lua Base64 URL-safe с алфавитом -_. */
    UE_ACTION_BASE64_URL_DECODE = 62, /**< Lua Base64 URL-safe, включая канонический хвост без padding. */
    UE_ACTION_LANGUAGE = 63, /**< Выбор языка подсветки; arg1 — идентификатор языка. */
    UE_ACTION_CANCEL = 20         /**< Отмена текущей операции без завершения приложения. */
} ue_action;

/** Caller-owned ABI metadata: size/major/minor — layout/version; request_bytes,
 * event_bytes, handle_bytes — точные sizeof; max_payload_bytes/queue_capacity
 * — bounded пределы транспорта. query_abi проверяет входной size. */
typedef struct ue_abi_info {
    uint32_t size, major, minor, request_bytes, event_bytes, handle_bytes, max_payload_bytes,
        queue_capacity;
} ue_abi_info;
/** Caller-owned request: size/major — layout, kind/flags — схема команды;
 * request_id ненулевой. view_handle/document_id/expected_revision/window_generation
 * задают snapshot binding, payload_handle заимствуется до Submit return,
 * arg0/arg1 — численные поля конкретной команды. */
typedef struct ue_request {
    uint32_t size, major, kind, flags;
    uint64_t request_id, view_handle, document_id, expected_revision, window_generation,
        payload_handle, arg0, arg1;
} ue_request;
/** Caller-owned event: size/major/kind/status задают layout/исход; sequence
 * монотонен, request_id коррелирует ACK. view_handle/document_id/revision/
 * window_generation — фактический binding; payload_handle owned caller-ом,
 * arg0/arg1 интерпретируются только по kind. */
typedef struct ue_event {
    uint32_t size, major, kind, status;
    uint64_t sequence, request_id, view_handle, document_id, revision, window_generation,
        payload_handle, arg0, arg1;
} ue_event;

/** Возвращает размеры/версию и bounded пределы native ABI без создания Qt.
 * @param info Обязательный caller-owned буфер; size заранее равен sizeof(ue_abi_info).
 * @return UE_OK после заполнения, UE_INVALID при неверном буфере; исключения
 * превращаются в UE_RESOURCE/UE_EXCEPTION. Владение буфером не забирается. */
ue_status ue_query_abi(ue_abi_info *info) UE_NOEXCEPT;
/** Копирует одну порцию в owned C++ payload; Go pointer не сохраняется.
 * @param bytes Заимствованные bytes, null допустим только при length=0.
 * @param length Размер 0..UE_MAX_PAYLOAD_BYTES; это не размер всего документа.
 * @param out Обязательный выходной opaque handle, caller освобождает ue_payload_free.
 * @return UE_OK, UE_INVALID либо отказ bounded slots/RAM/исключения; thread-safe. */
ue_status ue_payload_create(const uint8_t *bytes, uint64_t length, ue_handle *out) UE_NOEXCEPT;
/** Копирует ограниченную часть payload без выдачи borrowed C++ памяти.
 * @param payload Действующий opaque handle.
 * @param offset Byte offset не больше длины payload.
 * @param out Caller-owned буфер capacity bytes, null допустим при capacity=0.
 * @param capacity Максимум UE_MAX_PAYLOAD_BYTES, фактический остаток может быть меньше.
 * @param written Обязательный результат числа скопированных bytes.
 * @return UE_OK, UE_STALE_HANDLE/UE_INVALID либо отказ исключения; payload не освобождается. */
ue_status ue_payload_read(ue_handle payload, uint64_t offset, uint8_t *out, uint64_t capacity,
                          uint64_t *written) UE_NOEXCEPT;
/** Снимает единственное владение payload и его RAM учёт.
 * @param payload Действующий owned opaque handle, не указатель.
 * @return UE_OK либо UE_STALE_HANDLE для нуля/повтора/чужого handle;
 * прочие исключения преобразуются в status. После успеха читать handle нельзя. */
ue_status ue_payload_free(ue_handle payload) UE_NOEXCEPT;

// QApplication создаётся/выполняется/освобождается на закреплённом GUI-потоке.
// Если QApplication уже принадлежит native harness, его владение не забирается.
/** Создаёт Qt lifecycle record на первоначальном GUI потоке.
 * @param major Ожидаемая UE_ABI_MAJOR.
 * @param out Обязательный результат owned application handle; ошибка оставляет ноль.
 * @return UE_OK либо mismatch/thread/invalid/resource/exception status.
 * Существующий QApplication harness заимствуется; QWidget pointers не экспортируются. */
ue_status ue_app_create(uint32_t major, ue_handle *out) UE_NOEXCEPT;
/** Исполняет блокирующий Qt event loop на том же GUI потоке.
 * @param application Действующий application handle.
 * @param exit_code Обязательный caller-owned результат exit code QApplication.
 * @return UE_OK либо stale/thread/busy/invalid/resource/exception;
 * завершение event loop не подтверждает доменный Save или physical worker Wait. */
ue_status ue_app_exec(ue_handle application, int32_t *exit_code) UE_NOEXCEPT;
/** Создаёт и показывает shell приложения на исходном GUI потоке.
 * @param application Действующий application handle.
 * @return UE_OK либо stale/thread/resource/exception status.
 * Файловые I/O и публикация Go root не выполняются. */
ue_status ue_app_show(ue_handle application) UE_NOEXCEPT;
/** Thread-safe ставит выход event loop в очередь; вызов не ожидает Exit.
 * @param application Действующий application handle.
 * @return UE_OK принятия либо stale/resource/exception; caller отдельно
 * завершает controller/workers и дожидается ue_app_exec перед dispose. */
ue_status ue_app_quit(ue_handle application) UE_NOEXCEPT;
/** Уничтожает record, owned QObject и Qt payload событий на GUI потоке.
 * @param application Действующий owned application handle.
 * @return UE_OK, UE_BUSY при Run/pending/live views, либо stale/thread/exception.
 * Заимствованный QApplication не удаляется; после успеха handle недействителен. */
ue_status ue_app_dispose(ue_handle application) UE_NOEXCEPT;

// Submit копирует header и принадлежащий C++ payload до возврата; queued
// delivery. Poll/payload-функции не обращаются к QWidget и допустимы вне
// GUI-потока.
/** Синхронно копирует header/payload и ставит исполнение в bounded GUI queue.
 * @param application Действующий application handle; вызов допустим вне GUI потока.
 * @param request Заимствованный checked size/major/kind/flags header с ненулевым request_id.
 * @return UE_OK означает принятие, не исполнение; результат приходит ACK через poll.
 * Busy/invalid/stale/resource/exception не подтверждают исполнение. Исходный
 * payload handle можно освободить после возврата; Go pointers не сохраняются. */
ue_status ue_submit(ue_handle application, const ue_request *request) UE_NOEXCEPT;
/** Thread-safe извлекает одно событие без ожидания GUI.
 * @param application Действующий application handle.
 * @param event Caller-owned буфер с size/major; payload_handle успешного
 * события передаёт владение caller и требует ue_payload_free.
 * @return UE_OK с событием, UE_EMPTY при пустой очереди либо
 * stale/mismatch/invalid/fault status; никакой текст ошибки не экспортируется. */
ue_status ue_poll_event(ue_handle application, ue_event *event) UE_NOEXCEPT;

#ifdef __cplusplus
}
#endif
#endif
