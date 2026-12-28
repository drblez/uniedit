// Package qt ограничивает unsafe/C ABI адаптером; QWidget pointers здесь нет.
// ABI 1.22 добавляет активацию окна при повторном запуске из Windows Shell.
package qt

/*
#cgo pkg-config: uniedit-ui
#include "bridge.h"
*/
import "C"

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"unsafe"
)

// Handle — opaque uint64 native capability, не адрес QWidget/Go объекта.
// Ноль недопустим, ownership/revision/thread проверяет bridge до использования.
type Handle uint64

// Status — закрытый код native ABI; ошибки превращаются в Error без текста
// C++ исключения. OK синхронного Submit не заменяет ACK исполнения команды.
type Status uint32

const (
	// ActivateWindowCommand поднимает существующее окно без изменения документов.
	ActivateWindowCommand = C.UE_CMD_ACTIVATE_WINDOW
	// UpdateResultCommand показывает исход проверки обновлений.
	UpdateResultCommand = C.UE_CMD_UPDATE_RESULT
	// OK — синхронный ABI вызов принят; результат queued команды подтверждается отдельным ACK.
	OK Status = C.UE_OK
	// Invalid — неверные параметры/схема без разрешения публиковать частичный результат.
	Invalid Status = C.UE_INVALID
	// ABIMismatch — несовместимая версия или размеры ABI структур.
	ABIMismatch Status = C.UE_ABI_MISMATCH
	// WrongThread — вызов требует исходный закреплённый GUI поток.
	WrongThread Status = C.UE_WRONG_THREAD
	// StaleHandle — opaque handle отсутствует или уже освобождён.
	StaleHandle Status = C.UE_STALE_HANDLE
	// StaleRevision — binding root/revision/window/sequence не совпадает с показанной версией.
	StaleRevision Status = C.UE_STALE_REVISION
	// Busy — bounded queue или lifecycle сейчас не допускает действие; запрос не принят.
	Busy Status = C.UE_BUSY
	// Resource — отказ памяти/ограниченного native ресурса без C++ исключения наружу.
	Resource Status = C.UE_RESOURCE
	// Exception — перехвачено внутреннее C++ исключение.
	Exception Status = C.UE_EXCEPTION
	// Empty — в очереди пока нет событий; это не ошибка приложения.
	Empty Status = C.UE_EMPTY
)
const (
	// MaxPayloadBytes — максимум одного owned C++ payload, 256 КиБ, не размер документа.
	MaxPayloadBytes = C.UE_MAX_PAYLOAD_BYTES
	// QueueCapacity — максимум accepted pending команд и ещё не прочитанных событий вместе, четыре.
	QueueCapacity = C.UE_QUEUE_CAPACITY
	// BarrierCommand — проверяет round-trip очереди; не изменяет документ.
	BarrierCommand = C.UE_CMD_BARRIER
	// Acknowledged — событие результата исполнения команды с исходным RequestID.
	Acknowledged = C.UE_EVENT_ACK
	// CreateEditorCommand — создаёт управляемую Scintilla проекцию после допуска памяти.
	CreateEditorCommand = C.UE_CMD_CREATE_EDITOR
	// BeginProjectionCommand — готовит новый Full/Windowed draft, сохраняя прежний видимый кадр.
	BeginProjectionCommand = C.UE_CMD_BEGIN_PROJECTION
	// AppendProjectionCommand — добавляет очередную проверенную UTF-8 порцию в projection draft.
	AppendProjectionCommand = C.UE_CMD_APPEND_PROJECTION
	// FinishProjectionCommand — завершает и публикует полный проверенный draft проекции.
	FinishProjectionCommand = C.UE_CMD_FINISH_PROJECTION
	// SetSelectionCommand — устанавливает локальные UTF-8 anchor/caret без текстовой правки.
	SetSelectionCommand = C.UE_CMD_SET_SELECTION
	// RevealSelection раскрывает скрытые исходные строки выбранного диапазона.
	RevealSelection = C.UE_SELECTION_REVEAL
	// RetainViewCommand — удерживает дополнительную ссылку на native view.
	RetainViewCommand = C.UE_CMD_RETAIN_VIEW
	// ReleaseViewCommand — снимает ссылку и уничтожает view после последней.
	ReleaseViewCommand = C.UE_CMD_RELEASE_VIEW
	// DisposeViewCommand — уничтожает view лишь при единственной оставшейся ссылке.
	DisposeViewCommand = C.UE_CMD_DISPOSE_VIEW
	// ShowViewCommand активирует готовый вид; Arg0=0 оставляет порядок вкладок,
	// иначе Arg0 — handle старой вкладки, перед которой ставится новая. Arg1=0.
	ShowViewCommand = C.UE_CMD_SHOW_VIEW
	// SetInputCommand задаёт допуск native ввода без изменения логического root,
	// завершает барьер действия и обновляет разрешение платформенного IME.
	// Отложенные клавиши сохраняют модификаторы исходного события.
	SetInputCommand = C.UE_CMD_SET_INPUT
	// ResolveEditCommand — заканчивает отклонённое native proposal и требует восстановления проекции.
	ResolveEditCommand = C.UE_CMD_RESOLVE_EDIT
	// EditBeginEvent — начало предложения правки с local range/group/sequence.
	EditBeginEvent = C.UE_EVENT_EDIT_BEGIN
	// EditDataEvent — следующая bounded порция UTF-8 native ввода.
	EditDataEvent = C.UE_EVENT_EDIT_DATA
	// EditEndEvent — окончание native proposal; Commit в Go подтверждается отдельно.
	EditEndEvent = C.UE_EVENT_EDIT_END
	// CreateBrowseCommand — создаёт SourceRoot Browse view без полной копии текста.
	CreateBrowseCommand = C.UE_CMD_CREATE_BROWSE
	// BeginPageCommand — начинает bounded Browse страницу, сохраняя прежний кадр до Finish.
	BeginPageCommand = C.UE_CMD_BEGIN_PAGE
	// AppendFragmentCommand — добавляет один горизонтальный фрагмент Browse с исходной строкой.
	AppendFragmentCommand = C.UE_CMD_APPEND_FRAGMENT
	// AppendFragmentsCommand — Пакет [uint32 size, fragment] в одном payload.
	AppendFragmentsCommand = C.UE_CMD_APPEND_FRAGMENTS
	// FinishProjectionStateCommand — Атомарный Finish + LE позиции; arg0 — допуск ввода.
	FinishProjectionStateCommand = C.UE_CMD_FINISH_PROJECTION_STATE
	// ResultsStateCommand — Metadata независимого набора, LE schema 1.
	ResultsStateCommand = C.UE_CMD_RESULTS_STATE
	// ResultsPageCommand — Bounded preview page, без полного массива items.
	ResultsPageCommand = C.UE_CMD_RESULTS_PAGE
	// ResultsCloseCommand — Освободить native набор после решения Go.
	ResultsCloseCommand = C.UE_CMD_RESULTS_CLOSE
	// ResultsEvent — числовое событие набора ID/generation/sequence; страница запрашивает count≤128.
	ResultsEvent = C.UE_EVENT_RESULTS
	// ResultsPageAction — запрашивает bounded окно preview независимого набора.
	ResultsPageAction = C.UE_RESULTS_PAGE
	// ResultsRepeatAction — повторяет запрос новым независимым набором.
	ResultsRepeatAction = C.UE_RESULTS_REPEAT
	// ResultsCloseAction — запрашивает закрытие набора после освобождения его владельцев.
	ResultsCloseAction = C.UE_RESULTS_CLOSE
	// ResultsNavigateAction — переходит к точному совпадению проверенной версии источника.
	ResultsNavigateAction = C.UE_RESULTS_NAVIGATE
	// ResultsExportAllAction — Весь подтверждённый префикс.
	ResultsExportAllAction = C.UE_RESULTS_EXPORT_ALL
	// ResultsExportSelectedAction — Payload: LE uint64 row IDs выбранных строк.
	ResultsExportSelectedAction = C.UE_RESULTS_EXPORT_SELECTED
	// ResultsCopyAction — Выбранные строки, либо весь набор при пустом выборе.
	ResultsCopyAction = C.UE_RESULTS_COPY
	// ResultsRecoverAction — Предложить продолжение/отказ от сохранённых экспортов.
	ResultsRecoverAction = C.UE_RESULTS_RECOVER
	// ResultsExportRangeAction — arg1=first, request_id=count, оба uint64.
	ResultsExportRangeAction = C.UE_RESULTS_EXPORT_RANGE
	// ResultsCopyRangeAction — Тот же выбор без ограничения native окном.
	ResultsCopyRangeAction = C.UE_RESULTS_COPY_RANGE
	// ResultsFilterAction — создаёт derived набор по сохранённым результатам без нового source search.
	ResultsFilterAction = C.UE_RESULTS_FILTER
	// ResultsNeighboursAction — запрашивает два соседних исходных контекста проверенной версии.
	ResultsNeighboursAction = C.UE_RESULTS_NEIGHBOURS
	// ResultContextCommand — показывает bounded JSON preview контекста после проверки версии набора.
	ResultContextCommand = C.UE_CMD_RESULT_CONTEXT
	// ExportRecoveryAction — Незавершённые экспорты независимо от вкладок.
	ExportRecoveryAction = C.UE_ACTION_EXPORT_RECOVERY
	// ShowLogAction — Открыть журнал редактора в просмотре, доступно без документа.
	ShowLogAction = C.UE_ACTION_SHOW_LOG
	// WrapAction переключает перенос по краю текстовой области текущей вкладки.
	WrapAction = C.UE_ACTION_WRAP
	// WrapCommand задаёт перенос: Arg0=0/1 при полном binding, без payload.
	WrapCommand = C.UE_CMD_WRAP
	// SearchDialogCommand — Открыть scope/query dialog без materialize pattern.
	SearchDialogCommand = C.UE_CMD_SEARCH_DIALOG
	// ReplacementReadCommand — Порция replacement: token/UTF-16 cursor.
	ReplacementReadCommand = C.UE_CMD_REPLACEMENT_READ
	// SelectPositionAction — передаёт локальные cursor/viewport и Shift, без текстовой правки.
	SelectPositionAction = C.UE_ACTION_SELECT_POSITION
	// XMLValidateAction — Структурная проверка XML без внешних ресурсов.
	XMLValidateAction = C.UE_ACTION_XML_VALIDATE
	// XMLFormatAction — Консервативный XML формат одной транзакцией.
	XMLFormatAction = C.UE_ACTION_XML_FORMAT
	// XMLTextAction — Поиск decoded XML текста.
	XMLTextAction = C.UE_ACTION_XML_TEXT
	// XMLAttributesAction — Поиск значений XML атрибутов.
	XMLAttributesAction = C.UE_ACTION_XML_ATTRIBUTES
	// XMLFoldAction — Сворачивание исходного XML элемента.
	XMLFoldAction = C.UE_ACTION_XML_FOLD
	// FoldBlockAction — Скрыть внутренние исходные строки выбранного блока.
	FoldBlockAction = C.UE_ACTION_FOLD_BLOCK
	// UnfoldAllAction — Раскрыть строки со сбросом фильтров.
	UnfoldAllAction = C.UE_ACTION_UNFOLD_ALL
	// JSONValidateAction — Проверить весь JSON.
	JSONValidateAction = C.UE_ACTION_JSON_VALIDATE
	// JSONFormatAction — Форматировать JSON одной транзакцией.
	JSONFormatAction = C.UE_ACTION_JSON_FORMAT
	// JSONKeysAction — Буквальный поиск только в ключах JSON.
	JSONKeysAction = C.UE_ACTION_JSON_KEYS
	// JSONValuesAction — Буквальный поиск только в значениях JSON.
	JSONValuesAction = C.UE_ACTION_JSON_VALUES
	// JSONLValidateAction — Проверить физические записи JSONL.
	JSONLValidateAction = C.UE_ACTION_JSONL_VALIDATE
	// JSONLFormatAction — Форматировать JSONL по записи на строку.
	JSONLFormatAction = C.UE_ACTION_JSONL_FORMAT
	// OnlyAction — Добавить буквальный фильтр полного root.
	OnlyAction = C.UE_ACTION_ONLY
	// ContextAction — Неотрицательный контекст опорных строк.
	ContextAction = C.UE_ACTION_CONTEXT
	// ExcludeAction — Исключить совпадения frozen visible области.
	ExcludeAction = C.UE_ACTION_EXCLUDE
	// ResetFilterAction — Снять все ограничения видимости.
	ResetFilterAction = C.UE_ACTION_RESET_FILTER
	// BuildIndexAction — Явное построение необязательного индекса.
	BuildIndexAction = C.UE_ACTION_BUILD_INDEX
	// BrowseStateCommand — Follow/автопрокрутка, безопасный UTF-8 статус.
	BrowseStateCommand = C.UE_CMD_BROWSE_STATE
	// FilterSwapCommand — Удержать прежний native-буфер и показать проекцию.
	FilterSwapCommand = C.UE_CMD_FILTER_SWAP
	// FilterRestoreCommand — Вернуть удержанный вид без пересоздания буфера.
	FilterRestoreCommand = C.UE_CMD_FILTER_RESTORE
	// LineLabelsCommand — LE пары local UTF-8 offset / исходный номер строки.
	LineLabelsCommand = C.UE_CMD_LINE_LABELS
	// ColumnsCommand — arg0 show, arg1 unknown fragment origin, без изменения текста.
	ColumnsCommand = C.UE_CMD_COLUMNS
	// CommandToggleCommand — Переключить Command ===> поле.
	CommandToggleCommand = C.UE_CMD_COMMAND_TOGGLE
	// CommandGrantCommand — допускает transfer команды: arg0 token, arg1 зарезервированные bytes.
	CommandGrantCommand = C.UE_CMD_COMMAND_GRANT
	// CommandReadCommand — читает порцию команды по token/UTF-16 cursor; ACK возвращает next/done.
	CommandReadCommand = C.UE_CMD_COMMAND_READ
	// LineToggleCommand — Показать/скрыть поле строковых команд.
	LineToggleCommand = C.UE_CMD_LINE_TOGGLE
	// LineGrantCommand — выдаёт aggregate RAM credit перед материализацией набора строковых команд.
	LineGrantCommand = C.UE_CMD_LINE_GRANT
	// LineReadCommand — читает bounded UTF-8 порцию строковых команд по token/byte cursor.
	LineReadCommand = C.UE_CMD_LINE_READ
	// LineResolveCommand — завершает token строковых команд с безопасным статусом исхода.
	LineResolveCommand = C.UE_CMD_LINE_RESOLVE
	// LineRowsCommand — передаёт bounded пары local UTF-8 offset/исходная строка текущего binding.
	LineRowsCommand = C.UE_CMD_LINE_ROWS
	// LineClearCommand — Очистить session marks после drain.
	LineClearCommand = C.UE_CMD_LINE_CLEAR
	// LineCommandEvent — передаёт token/верхнюю оценку bytes/число marks с binding текущего root.
	LineCommandEvent = C.UE_EVENT_LINE_COMMAND
	// LineCommandsAction — Включить поле слева от номера исходной строки.
	LineCommandsAction = C.UE_ACTION_LINE_COMMANDS
	// ProfileAction — Профиль и сочетания клавиш.
	ProfileAction = C.UE_ACTION_PROFILE
	// JSONTreeAction — открывает ленивое дерево текущего JSON root.
	JSONTreeAction = C.UE_ACTION_JSON_TREE
	// XMLTreeAction — открывает ленивое дерево XML с expanded namespace names.
	XMLTreeAction = C.UE_ACTION_XML_TREE
	// StructureCursorAction — находит узел текущего логического курсора без правки.
	StructureCursorAction = C.UE_ACTION_STRUCTURE_CURSOR
	// XPathAction — запрашивает XPath по текущему immutable XML snapshot.
	XPathAction = C.UE_ACTION_XPATH
	// StructureEvent — событие numeric document/revision/generation/node/action/first.
	StructureEvent = C.UE_EVENT_STRUCTURE
	// StructurePageCommand — заменяет bounded metadata страницу дерева/XPath схемы 1.
	StructurePageCommand = C.UE_CMD_STRUCTURE_PAGE
	// StructureClearCommand — очищает native tree cache до освобождения Go RAM admission.
	StructureClearCommand = C.UE_CMD_STRUCTURE_CLEAR
	// ProfileCommand проверяет (arg0=0), применяет (1) настройки UI либо читает
	// снимок оболочки (2, arg1=начало страницы до 256 вкладок). Снимок возвращает
	// owned JSON panels/tabs/zooms/dialogs, arg0=активный document ID,
	// arg1=число вкладок. При startup apply arg1=1 восстанавливает геометрию/layout.
	// arg0=3 принимает страницу порядка вкладок (до 256 строковых DocumentID),
	// arg1=её начало; валидация целой страницы предшествует перестановке Qt widgets.
	ProfileCommand = C.UE_CMD_PROFILE
	// RunScriptAction открывает локальный Lua-файл и выполняет его над текущим документом.
	RunScriptAction = C.UE_ACTION_RUN_SCRIPT
	// Base64EncodeAction кодирует выделение/документ потоковым Lua-скриптом.
	Base64EncodeAction = C.UE_ACTION_BASE64_ENCODE
	// Base64DecodeAction декодирует Base64 одной атомарной группой Undo.
	Base64DecodeAction = C.UE_ACTION_BASE64_DECODE
	// Base64URLEncodeAction использует URL-safe алфавит -_.
	Base64URLEncodeAction = C.UE_ACTION_BASE64_URL_ENCODE
	// Base64URLDecodeAction декодирует URL-safe, включая канонический хвост без padding.
	Base64URLDecodeAction = C.UE_ACTION_BASE64_URL_DECODE
	// ZoomCommand (ABI 1.20) восстанавливает масштаб вкладки: arg0=zoom+100 (0..200).
	// Binding обязателен; текст и история не меняются.
	ZoomCommand = C.UE_CMD_ZOOM
	// CommandClearCommand — Очистить только session input/history после drain.
	CommandClearCommand = C.UE_CMD_COMMAND_CLEAR
	// CommandResolveCommand — arg0 token, arg1 outcome; безопасный статус.
	CommandResolveCommand = C.UE_CMD_COMMAND_RESOLVE
	// CommandEvent — передаёт token, верхнюю оценку UTF-8 bytes и число native blocks.
	CommandEvent = C.UE_EVENT_COMMAND
	// CommandAction — показывает поле текстовых команд редактора с закрытой грамматикой.
	CommandAction = C.UE_ACTION_COMMAND
	// OpenBrowseAction — Открыть SourceRoot без подготовки Edit.
	OpenBrowseAction = C.UE_ACTION_OPEN_BROWSE
	// FollowAction — Независимое включение/выключение наблюдения.
	FollowAction = C.UE_ACTION_FOLLOW
	// AutoScrollAction — Отдельная автопрокрутка наблюдаемого файла.
	AutoScrollAction = C.UE_ACTION_AUTOSCROLL
	// PrepareEditAction — Явная подготовка защищённого Edit из Browse.
	PrepareEditAction = C.UE_ACTION_PREPARE_EDIT
	// NavigationStateCommand — передаёт исходные uint64 total/position и нормализованную позицию полосы.
	NavigationStateCommand = C.UE_CMD_NAVIGATION_STATE
	// GoToLineAction — Переход к исходной строке uint64.
	GoToLineAction = C.UE_ACTION_GOTO_LINE
	// SeekAction — arg1 — нормализованный offset 0..1000000.
	SeekAction = C.UE_ACTION_SEEK
	// InputAdmissionCommand — arg0 0/1; ACK arg0 — прежний допуск.
	InputAdmissionCommand = C.UE_CMD_INPUT_ADMISSION
	// SearchGrantCommand — Допуск query transfer: arg0 token, arg1 RAM bytes.
	SearchGrantCommand = C.UE_CMD_SEARCH_GRANT
	// SearchReadCommand — Порция UTF-8 query: arg0 token, arg1 UTF-16 cursor.
	SearchReadCommand = C.UE_CMD_SEARCH_READ
	// SearchResolveCommand — Query done/retry/cancel после admitted transfer.
	SearchResolveCommand = C.UE_CMD_SEARCH_RESOLVE
	// SearchQueryEvent — передаёт token и запрос Cancel/admission с верхней оценкой UTF-8 bytes.
	SearchQueryEvent = C.UE_EVENT_SEARCH_QUERY
	// PanelStateEvent — payload с JSON запомненных значений панелей для профиля.
	PanelStateEvent = C.UE_EVENT_PANEL_STATE
	// CheckUpdateEvent — пользовательский запрос проверки обновлений.
	CheckUpdateEvent = C.UE_EVENT_CHECK_UPDATE
	// InstallUpdateEvent подтверждает загрузку и запуск установщика.
	InstallUpdateEvent = C.UE_EVENT_INSTALL_UPDATE
	// FinishPageCommand — публикует готовую Browse страницу без изменения источника.
	FinishPageCommand = C.UE_CMD_FINISH_PAGE
	// AcceptEditCommand — принимает подтверждённый Go Commit и обновляет native revision/window binding.
	// Сохраняет зарезервированную ширину колонки строковых команд.
	AcceptEditCommand = C.UE_CMD_ACCEPT_EDIT
	// SetTabStateCommand — обновляет metadata/dirty/имя вкладки без правки текста.
	// ReadOnly в metadata запрещает постоянный ввод, сохраняя Copy/выделение;
	// он отделён от временного запрета захвата до ACK или завершения Go action.
	SetTabStateCommand = C.UE_CMD_SET_TAB_STATE
	// GlobalActionsCommand — обновляет доступность глобальных действий по состоянию Go.
	GlobalActionsCommand = C.UE_CMD_GLOBAL_ACTIONS
	// OpenDialogCommand — открывает диалог выбора файла, результат проходит общий маршрут OpenPath.
	OpenDialogCommand = C.UE_CMD_OPEN_DIALOG
	// NoticeCommand — показывает безопасный UTF-8 статус без замены текста документа.
	NoticeCommand = C.UE_CMD_NOTICE
	// OpenPathDoneCommand — подтверждает обработку очередного пути открытия.
	OpenPathDoneCommand = C.UE_CMD_OPEN_PATH_DONE
	// CancelOpenCommand — отменяет текущий transfer путей открытия.
	CancelOpenCommand = C.UE_CMD_CANCEL_OPEN
	// PasteCommand — Начать native streaming clipboard proposal.
	PasteCommand = C.UE_CMD_PASTE
	// ClipboardBeginCommand — Зарезервировать полный clipboard draft после admission.
	ClipboardBeginCommand = C.UE_CMD_CLIPBOARD_BEGIN
	// ClipboardChunkCommand — Добавить UTF-8 chunk в draft по ожидаемому offset.
	ClipboardChunkCommand = C.UE_CMD_CLIPBOARD_CHUNK
	// ClipboardCommitCommand — Опубликовать только полный и корректный draft.
	ClipboardCommitCommand = C.UE_CMD_CLIPBOARD_COMMIT
	// ClipboardAbortCommand — Освободить draft без изменения clipboard.
	ClipboardAbortCommand = C.UE_CMD_CLIPBOARD_ABORT
	// CaptureViewCommand — Вернуть owned LE anchor/caret/viewport/xOffset.
	CaptureViewCommand = C.UE_CMD_CAPTURE_VIEW
	// ScrollViewCommand — Восстановить локальный viewport и horizontal offset.
	ScrollViewCommand = C.UE_CMD_SCROLL_VIEW
	// EditDataDoneCommand — Вернуть кредит последней записанной Data порции.
	EditDataDoneCommand = C.UE_CMD_EDIT_DATA_DONE
	// SwapViewCommand — Заменить прежний вид готовой проекцией.
	SwapViewCommand = C.UE_CMD_SWAP_VIEW
	// NavigateLocalCommand — Выполнить навигацию и вернуть owned snapshot.
	NavigateLocalCommand = C.UE_CMD_NAVIGATE_LOCAL
	// StylePaletteCommand задаёт палитру и язык подсветки в Arg1.
	StylePaletteCommand = C.UE_CMD_STYLE_PALETTE
	// StyleRolesCommand передаёт роли: Arg0 — смещение, Arg1 — идентификатор языка.
	StyleRolesCommand = C.UE_CMD_STYLE_ROLES
	// StyleFoldsCommand передаёт уровни свёртки: Arg0 — первая строка, Arg1 — язык.
	StyleFoldsCommand = C.UE_CMD_STYLE_FOLDS
	// HighlightAction — Явный повтор/выключение подсветки после отказа.
	HighlightAction = C.UE_ACTION_HIGHLIGHT
	// LanguageAction выбирает язык подсветки текущей вкладки.
	LanguageAction = C.UE_ACTION_LANGUAGE
	// DialogCommand открывает неблокирующий диалог с correlation token.
	// kind 13 запоминает число строк контекста; kind 6 — ввод текущей операции.
	DialogCommand = C.UE_CMD_DIALOG
	// CancelDialogCommand — Закрыть диалог с результатом Cancel.
	CancelDialogCommand = C.UE_CMD_CANCEL_DIALOG
	// DialogEvent — Ответ на UE_CMD_DIALOG: arg0=вид, arg1=выбор.
	DialogEvent = C.UE_EVENT_DIALOG
	// CancelAction — Отмена текущей операции без завершения приложения.
	CancelAction = C.UE_ACTION_CANCEL
	// OpenEncodingAction — Явный выбор кодировки перед открытием.
	OpenEncodingAction = C.UE_ACTION_OPEN_ENCODING
	// NavigateAction — Навигация Windowed по логическому root.
	NavigateAction = C.UE_ACTION_NAVIGATE
	// OpenPathEvent — передаёт один выбранный/перетащенный/CLI путь в общий обработчик Go.
	OpenPathEvent = C.UE_EVENT_OPEN_PATH
	// NewAction — создаёт новый логический документ.
	NewAction = C.UE_ACTION_NEW
	// OpenAction — запрашивает открытие файла общим обработчиком.
	OpenAction = C.UE_ACTION_OPEN
	// SaveAsAction — сохраняет отдельное назначение с новым source binding после успеха.
	SaveAsAction = C.UE_ACTION_SAVE_AS
	// CopyAction — копирует логическое выделение, включая участки вне рабочего окна.
	CopyAction = C.UE_ACTION_COPY
	// CutAction — удаляет выделение лишь после успешного копирования.
	CutAction = C.UE_ACTION_CUT
	// PasteAction — передаёт streaming clipboard proposal одной группе Go истории.
	PasteAction = C.UE_ACTION_PASTE
	// FindAction — открывает поиск текущего документа.
	FindAction = C.UE_ACTION_FIND
	// FindNextAction — находит следующее совпадение полного логического документа.
	FindNextAction = C.UE_ACTION_FIND_NEXT
	// FindFilesAction — Дисковый полный поиск, доступен без документа.
	FindFilesAction = C.UE_ACTION_FIND_FILES
	// ReplaceAction — открывает явную замену с общей отменяемой транзакцией.
	ReplaceAction = C.UE_ACTION_REPLACE
	// CloseTabAction — закрывает вкладку после решения о dirty тексте.
	CloseTabAction = C.UE_ACTION_CLOSE_TAB

	// NextPageAction — переходит к следующему рабочему окну без очистки прежнего кадра.
	NextPageAction = C.UE_ACTION_NEXT_PAGE
	// PreviousPageAction — переходит к предыдущему окну того же документа.
	PreviousPageAction = C.UE_ACTION_PREVIOUS_PAGE
	// FullProjection — весь логический root представлен одним native текстом.
	FullProjection = C.UE_FULL
	// WindowedProjection — native текст содержит рабочее окно того же root и общей истории.
	WindowedProjection = C.UE_WINDOWED
	// ActionEvent — передаёт числовое пользовательское действие, не команду ОС.
	ActionEvent = C.UE_EVENT_ACTION
	// SelectAllAction — выделяет весь root, не только native окно.
	SelectAllAction = C.UE_ACTION_SELECT_ALL
	// UndoAction — отменяет одну группу общей истории Go.
	UndoAction = C.UE_ACTION_UNDO
	// RedoAction — повторяет одну группу общей истории Go.
	RedoAction = C.UE_ACTION_REDO
	// SaveAction — сохраняет весь текущий logical root явным действием.
	SaveAction = C.UE_ACTION_SAVE
	// CloseAction — запрашивает закрытие приложения с сохранением/защитой dirty документов.
	CloseAction = C.UE_ACTION_CLOSE
)

// Статусы UpdateResultCommand, для UpdateAvailable payload содержит тег выпуска.
const (
	UpdateCurrent        = C.UE_UPDATE_CURRENT
	UpdateAvailable      = C.UE_UPDATE_AVAILABLE
	UpdateUnavailable    = C.UE_UPDATE_UNAVAILABLE
	UpdateDownloadFailed = C.UE_UPDATE_DOWNLOAD_FAILED
)

// Error хранит Status native вызова; Error() выдаёт безопасный числовой код.
// Не содержит пользовательского текста или указателя на C++ exception.
type Error struct{ Status Status }

// Error возвращает только числовой Status native отказа, nil receiver —
// фиксированное сообщение. Текст документов/путей в описание не включается.
func (e *Error) Error() string {
	if e == nil {
		return "ошибка native UI"
	}
	return fmt.Sprintf("ошибка native UI (код %d)", e.Status)
}

// EditFrame не удерживает native память. DecodeEditFrame всегда освобождает
// owned payload, включая malformed/stale ответы, которые вызывающий отбрасывает.
type EditFrame struct {
	// Event — исходные numeric bindings без payload handle; Start/End —
	// локальные UTF-8 границы Begin, GroupID — группа общей Go истории.
	Event               Event
	Start, End, GroupID uint64
	// Data — owned Go bytes одной Data порции, отсутствуют у Begin/End.
	Data []byte
	// Provisional (ABI 1.19) означает уже показанную bounded native правку.
	// Ей не нужен streaming DataDone; успешный Commit допускает ACCEPT без
	// перепроекции, а следующий preview сохраняется до собственного подтверждения.
	Provisional bool
}

// BrowseFragmentPayload содержит только один ограниченный горизонтальный
// фрагмент. OriginalLine==0 означает неизвестный номер; synthetic не нумеруется.
// Text — байты проекции: недопустимые в UTF-8 байты передаются как есть, их
// показывает BigFileView блоками xHH.
func BrowseFragmentPayload(originalLine, offset, flags uint64, text []byte) ([]byte, error) {
	if len(text) == 0 || len(text) > 64<<10 || flags&^uint64(7) != 0 || flags&4 != 0 && originalLine != 0 {
		return nil, &Error{Status: Invalid}
	}
	for i, b := range text {
		if b == '\n' && i != len(text)-1 || b == '\r' && i != len(text)-1 && !(i == len(text)-2 && text[i+1] == '\n') {
			return nil, &Error{Status: Invalid}
		}
	}
	result := make([]byte, 24+len(text))
	binary.LittleEndian.PutUint64(result, originalLine)
	binary.LittleEndian.PutUint64(result[8:], offset)
	binary.LittleEndian.PutUint64(result[16:], flags)
	copy(result[24:], text)
	return result, nil
}

// DecodeEditFrame принимает event вида EditBegin/EditData/EditEnd и забирает
// владение event.Payload: читает и вызывает FreePayload до возврата даже при
// malformed/stale ответе. Возвращает owned EditFrame с Go bytes либо ошибку ABI/
// bindings/схемы. Payload в frame.Event обнулён; повторно освобождать исходный
// handle caller не должен. Full root/history изменяет только доменный Commit.
func DecodeEditFrame(event Event) (EditFrame, error) {
	frame := EditFrame{Event: event}
	frame.Event.Payload = 0
	if event.Payload != 0 {
		data, err := ReadPayload(event.Payload, 0, MaxPayloadBytes)
		freeErr := FreePayload(event.Payload)
		if err != nil {
			return EditFrame{}, err
		}
		if freeErr != nil {
			return EditFrame{}, freeErr
		}
		frame.Data = data
	}
	if event.View == 0 || event.DocumentID == 0 || event.Revision == 0 || event.WindowGeneration == 0 || event.Arg0 == 0 || event.Status > Empty {
		return EditFrame{}, &Error{Status: Invalid}
	}
	switch event.Kind {
	case EditBeginEvent:
		origin := event.Arg1 & 0xffffffff
		if event.Status != OK || len(frame.Data) != 24 || origin < 1 || origin > 4 || event.Arg1>>32 > 1 || event.Arg1>>32 == 1 && origin > 2 {
			return EditFrame{}, &Error{Status: Invalid}
		}
		frame.Provisional = event.Arg1>>32 == 1 || origin == 1
		frame.Event.Arg1 = origin
		frame.Start = binary.LittleEndian.Uint64(frame.Data[:8])
		frame.End = binary.LittleEndian.Uint64(frame.Data[8:16])
		frame.GroupID = binary.LittleEndian.Uint64(frame.Data[16:24])
		frame.Data = nil
		if frame.Start > frame.End || frame.GroupID == 0 {
			return EditFrame{}, &Error{Status: Invalid}
		}
	case EditDataEvent:
		if event.Status != OK || len(frame.Data) == 0 {
			return EditFrame{}, &Error{Status: Invalid}
		}
	case EditEndEvent:
		if len(frame.Data) != 0 {
			return EditFrame{}, &Error{Status: Invalid}
		}
	default:
		return EditFrame{}, &Error{Status: Invalid}
	}
	return frame, nil
}

// statusError переводит ненулевой native status в безопасный Go Error, UE_OK — в nil.
func statusError(status C.ue_status) error {
	if status == C.UE_OK {
		return nil
	}
	return &Error{Status: Status(status)}
}

// ABIInfo содержит Major/Minor версии, RequestBytes/EventBytes/HandleBytes
// ABI размеров, MaxPayloadBytes одной порции и QueueCapacity pending+events.
// Получается QueryABI, а не из произвольного пользовательского файла.
type ABIInfo struct{ Major, Minor, RequestBytes, EventBytes, HandleBytes, MaxPayloadBytes, QueueCapacity uint32 }

// QueryABI возвращает значения native ABI и ошибку вызова/совместимости.
// Параметров нет; проверяет совпадение major, minor не старее ожидаемого,
// размеры Request/Event и 64-битного Handle. QWidget/QApplication не создаёт.
func QueryABI() (ABIInfo, error) {
	info := C.ue_abi_info{size: C.uint32_t(C.sizeof_ue_abi_info)}
	if err := statusError(C.ue_query_abi(&info)); err != nil {
		return ABIInfo{}, err
	}
	if info.major != C.UE_ABI_MAJOR || info.minor < C.UE_ABI_MINOR || info.request_bytes != C.sizeof_ue_request || info.event_bytes != C.sizeof_ue_event || info.handle_bytes != 8 {
		return ABIInfo{}, &Error{Status: ABIMismatch}
	}
	return ABIInfo{Major: uint32(info.major), Minor: uint32(info.minor), RequestBytes: uint32(info.request_bytes), EventBytes: uint32(info.event_bytes), HandleBytes: uint32(info.handle_bytes), MaxPayloadBytes: uint32(info.max_payload_bytes), QueueCapacity: uint32(info.queue_capacity)}, nil
}

// NewPayload принимает заимствованный data≤MaxPayloadBytes, копирует его
// в owned C++ payload и возвращает ненулевой Handle либо ошибку status.
// Go bytes после возврата свободны; caller обязан FreePayload полученного
// handle. Функция thread-safe и не сохраняет Go pointer в native памяти.
func NewPayload(data []byte) (Handle, error) {
	if len(data) > MaxPayloadBytes {
		return 0, &Error{Status: Invalid}
	}
	var handle C.ue_handle
	status := C.ue_payload_create((*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(data))), C.uint64_t(len(data)), &handle)
	runtime.KeepAlive(data)
	return Handle(handle), statusError(status)
}

// ReadPayload принимает owned handle, byte offset и capacity≤MaxPayloadBytes.
// Возвращает отдельный Go slice фактически скопированных bytes либо ошибку
// handle/границ/ABI; handle не освобождает. Читает не больше остатка payload,
// не возвращает borrowed C++ pointer и допустима вне GUI потока.
func ReadPayload(handle Handle, offset uint64, capacity uint32) ([]byte, error) {
	if capacity > MaxPayloadBytes {
		return nil, &Error{Status: Invalid}
	}
	data := make([]byte, capacity)
	var written C.uint64_t
	status := C.ue_payload_read(C.ue_handle(handle), C.uint64_t(offset), (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(data))), C.uint64_t(capacity), &written)
	runtime.KeepAlive(data)
	if err := statusError(status); err != nil {
		return nil, err
	}
	if uint64(written) > uint64(len(data)) {
		return nil, &Error{Status: Invalid}
	}
	return data[:uint64(written)], nil
}

// FreePayload освобождает owned handle и возвращает nil либо native ошибку.
// Повтор/нулевой/чужой handle дают StaleHandle, не подтверждая новое владение.
// После успешного освобождения ReadPayload этого handle недопустим.
func FreePayload(handle Handle) error { return statusError(C.ue_payload_free(C.ue_handle(handle))) }

// Application владеет opaque handle native Qt record. New/Run/Dispose требуют
// исходный GUI поток; Submit/Poll/Quit и payload операции thread-safe.
// Go controller владеет model/WAL/workers отдельно от QWidget lifecycle.
type Application struct{ handle Handle }

// New/Run/Dispose вызываются на первоначальном runtime.LockOSThread-потоке.
// NewApplication создаёт owned Application capability на первоначальном
// runtime.LockOSThread GUI потоке либо возвращает native ошибку. Параметров нет.
// Существующий QApplication native harness заимствуется; caller обязан Run/
// завершение/Dispose на том же потоке, pointers QWidget в Go не передаются.
func NewApplication() (*Application, error) {
	var handle C.ue_handle
	if err := statusError(C.ue_app_create(C.UE_ABI_MAJOR, &handle)); err != nil {
		return nil, err
	}
	return &Application{handle: Handle(handle)}, nil
}

// Run исполняет блокирующий Qt event loop на исходном GUI потоке.
// Возвращает exit code и native ошибку; nil receiver — Invalid, повторный
// одновременный запуск — Busy. Go controller работает отдельно и вызывает Quit;
// после возврата caller завершает owners и Dispose.
func (a *Application) Run() (int32, error) {
	if a == nil {
		return 0, &Error{Status: Invalid}
	}
	var code C.int32_t
	err := statusError(C.ue_app_exec(C.ue_handle(a.handle), &code))
	return int32(code), err
}

// Show создаёт/показывает главное окно a на исходном GUI потоке.
// Возвращает native ошибку либо nil; не открывает пользовательские файлы
// и не выполняет model I/O. nil receiver/устаревший handle отвергаются.
func (a *Application) Show() error {
	if a == nil {
		return &Error{Status: Invalid}
	}
	return statusError(C.ue_app_show(C.ue_handle(a.handle)))
}

// Quit thread-safe ставит выход Qt event loop в очередь. Возвращает status
// принятия либо ошибку handle/ресурса; nil не означает фактический Run exit.
// Caller отдельно завершает controller/workers и ждёт Run перед Dispose.
func (a *Application) Quit() error {
	if a == nil {
		return &Error{Status: Invalid}
	}
	return statusError(C.ue_app_quit(C.ue_handle(a.handle)))
}

// Dispose освобождает native record/window/controller на исходном GUI потоке.
// Возвращает Busy при работающем Run/pending commands/live views, другую
// native ошибку либо nil. Заимствованный QApplication harness не уничтожает;
// повторное использование handle после успеха недопустимо.
func (a *Application) Dispose() error {
	if a == nil {
		return &Error{Status: Invalid}
	}
	return statusError(C.ue_app_dispose(C.ue_handle(a.handle)))
}

// Request задаёт Kind команды, Flags её закрытой схемы и ненулевой ID.
// View/DocumentID/ExpectedRevision/WindowGeneration связывают snapshot;
// Payload — заимствованный owned handle, Arg0/Arg1 — численные поля конкретной
// команды из bridge-worker.md. Submit копирует запрос, C pointers здесь нет.
type Request struct {
	Kind, Flags                                    uint32
	ID                                             uint64
	View                                           Handle
	DocumentID, ExpectedRevision, WindowGeneration uint64
	Payload                                        Handle
	Arg0, Arg1                                     uint64
}

// Submit принимает request с ненулевым ID, checked Kind/Flags/bindings и
// заимствованным payload handle. Native синхронно копирует header/payload
// и ставит исполнение в bounded GUI очередь. Возвращает ошибку допуска/ABI/
// handle/Busy либо nil принятия, не успеха исполнения; результат приходит ACK
// через Poll. После возврата исходный payload handle можно освободить.
func (a *Application) Submit(request Request) error {
	if a == nil {
		return &Error{Status: Invalid}
	}
	header := C.ue_request{size: C.uint32_t(C.sizeof_ue_request), major: C.UE_ABI_MAJOR, kind: C.uint32_t(request.Kind), flags: C.uint32_t(request.Flags), request_id: C.uint64_t(request.ID), view_handle: C.uint64_t(request.View), document_id: C.uint64_t(request.DocumentID), expected_revision: C.uint64_t(request.ExpectedRevision), window_generation: C.uint64_t(request.WindowGeneration), payload_handle: C.uint64_t(request.Payload), arg0: C.uint64_t(request.Arg0), arg1: C.uint64_t(request.Arg1)}
	return statusError(C.ue_submit(C.ue_handle(a.handle), &header))
}

// Event содержит Kind/Status, монотонную Sequence, исходный RequestID, View
// и DocumentID/Revision/WindowGeneration binding ответа. Payload после Poll
// owned caller-ом; Arg0/Arg1 определяет вид события. Metadata не является
// самостоятельным подтверждением доменного Commit либо physical worker Wait.
type Event struct {
	Kind                                   uint32
	Status                                 Status
	Sequence, RequestID                    uint64
	View                                   Handle
	DocumentID, Revision, WindowGeneration uint64
	Payload                                Handle
	Arg0, Arg1                             uint64
}

// Poll thread-safe извлекает одно owned Event либо возвращает available=false
// при пустой очереди. Возвращает event/available/ошибку native transport;
// успешный event.Payload принадлежит caller и требует FreePayload. Не ожидает
// GUI и не трактует queued ACK как подтверждение доменного WAL/Save.
func (a *Application) Poll() (Event, bool, error) {
	if a == nil {
		return Event{}, false, &Error{Status: Invalid}
	}
	header := C.ue_event{size: C.uint32_t(C.sizeof_ue_event), major: C.UE_ABI_MAJOR}
	status := C.ue_poll_event(C.ue_handle(a.handle), &header)
	if status == C.UE_EMPTY {
		return Event{}, false, nil
	}
	if err := statusError(status); err != nil {
		return Event{}, false, err
	}
	return Event{Kind: uint32(header.kind), Status: Status(header.status), Sequence: uint64(header.sequence), RequestID: uint64(header.request_id), View: Handle(header.view_handle), DocumentID: uint64(header.document_id), Revision: uint64(header.revision), WindowGeneration: uint64(header.window_generation), Payload: Handle(header.payload_handle), Arg0: uint64(header.arg0), Arg1: uint64(header.arg1)}, true, nil
}
