#ifndef UNIEDIT_SCINTILLA_VIEW_H
#define UNIEDIT_SCINTILLA_VIEW_H

#include "bridge.h"
#include <QByteArray>
#include <QPointer>
#include <QThread>
#include <functional>
#include <memory>
#include <unordered_map>

class ScintillaEditBase;
namespace uniedit {
/** lineNumberMargin пересчитывает поле номеров после смены шрифта или масштаба. */
void lineNumberMargin(ScintillaEditBase *editor, ue_projection mode);
/** sourceNumberMargin расширяет поле номеров исходных строк Windowed до ширины номера widest;
 * поле не сужается, чтобы прокрутка к меньшим номерам не сдвигала текст. */
void sourceNumberMargin(ScintillaEditBase *editor, quint64 widest);
/** setEditorNumberPrefixColumns резервирует место для строковых команд в той же
 * колонке, что номера; ACK и overlay используют одну политику ширины.
 * @param editor Показанный Scintilla Editor; заимствуется на GUI-потоке.
 * @param columns Минимальное число знаков, ограничивается диапазоном 0..64;
 * ноль возвращает естественную ширину номеров.
 * @return Ничего; обновляет ширину сразу, до следующего Paint. */
void setEditorNumberPrefixColumns(ScintillaEditBase *editor, int columns);
/** queueEditorAction ставит действие за накопленным вводом и удерживает
 * следующий ввод до ответа Go.
 * @param editor Показанный Scintilla виджет; draft и сторонний Base не допускаются.
 * @param send Callback доставки события, повторяется только при UE_BUSY.
 * @param barrier Удерживать следующий ввод до ответа Go; false для Close,
 * диалог отказа которого может завершиться без обновления состояния вкладки.
 * @return true для owned Editor с поставленным callback; false для другого
 * Scintilla виджета, caller доставляет действие обычным путём. */
bool queueEditorAction(ScintillaEditBase *editor, std::function<ue_status()> send, bool barrier = true);
/** Ставит команду обработки текста за накопленным вводом полного редактора.
 * Результат передаётся одной заменой через общий протокол правок. */
bool queueEditorTextCommand(ScintillaEditBase *editor, unsigned message);
struct BrowseDocument;
class MainWindow;
class ClipboardTransfer;
/** NativeEventSink принимает ue_event; UE_OK передаёт очередь владению payload,
 * при ошибке payload освобождает отправитель. Исключения не пересекают C ABI. */
using NativeEventSink = std::function<ue_status(ue_event)>;
/** Канал событий: sendEvent передаёт обычное owned событие, reserve/release
 * управляют numeric кредитами, publishReserved потребляет один резерв.
 * editAvailable/tryAcquireEdit/releaseEdit сериализуют proposal всего приложения. */
struct NativeEventChannel {
    NativeEventSink sendEvent;
    std::function<ue_status(size_t)> reserve;
    NativeEventSink publishReserved;
    std::function<void(size_t)> release;
    /** editAvailable/tryAcquireEdit/releaseEdit ограничивают приложение одним proposal. */
    std::function<bool()> editAvailable, tryAcquireEdit;
    std::function<void()> releaseEdit;
};
/** @return Новый монотонный ненулевой handle либо 0 при исчерпании uint64; IDs не повторяются. */
ue_handle newHandle() noexcept;

// Сами immutable segments и перевод UTF-8 -> raw принадлежат Go Viewport.
// Native хранит привязку к той же карте, а не объявляет offset адресом файла.
struct WindowMapBinding {
    uint64_t root = 0, revision = 0, generation = 0, length = 0;
};
/** NativeDocument — только GUI-проекция Go root. handle/documentID и версии
 * связывают editor; mode/windowMap задают карту, pendingSeq/lastNativeSeq — ввод,
 * references — удержание вида. staged/stagedMode/loaded проверяют полноту новой
 * проекции; её байты не проверяются на UTF-8, потому что недопустимые байты Scintilla
 * показывает блоками xHH. loading/programmatic/failedProjection/inputEnabled/
 * provisionalEdit запрещают неподтверждённые правки. Текстовой истории здесь нет. */
struct NativeDocument {
    ue_handle handle = 0;
    uint64_t documentID = 0, projectedRevision = 0, windowGeneration = 0;
    ue_projection mode = UE_FULL;
    WindowMapBinding windowMap;
    uint64_t pendingSeq = 0, lastNativeSeq = 0, references = 1;
    QPointer<ScintillaEditBase> editor;
    /** draftEditor скрыт и принадлежит editor; текущая Document не меняется до Finish. */
    QPointer<ScintillaEditBase> draftEditor;
    bool loading = false, programmatic = false, failedProjection = false, inputEnabled = false,
         provisionalEdit = false;
    /** inputPermitted — право Go, отдельно от временного запрета capture до ACK;
     * IME не отключается между двумя буквами из-за занятого edit credit. */
    bool inputPermitted = false;
    WindowMapBinding staged;
    ue_projection stagedMode = UE_FULL;
    /** replacing — прежний вид, остающийся видимым до атомарного swap. */
    ue_handle replacing = 0;
    /** hidden удерживает исходный widget при недеструктивной фильтрации. */
    bool hidden = false;
    /** retained — единственный исходный вид, возвращаемый RESET. */
    ue_handle retained = 0;
    /** selectionSerial меняется только от пользовательской навигации/мыши. */
    uint64_t selectionSerial = 0;
    uint64_t loaded = 0;
};

/** NativeController владеет native видами на одном GUI-потоке; публикацию
 * root/history и файловое I/O выполняет Go coordinator. */
class NativeController final {
  public:
/** @param channel Owned очередь/кредиты native событий; QObject widgets остаются на GUI-потоке. */
    explicit NativeController(NativeEventChannel channel);
/** Освобождает виды и unpublished clipboard draft, не выполняя файловое сохранение. */
    ~NativeController();
/** Проверяет/выполняет одну закрытую команду проекции.
 * @param request Версии, handle и numeric аргументы.
 * @param payload Заимствованные до возврата bytes без Go pointers.
 * @param reply Получает numeric/owned payload результат для ACK.
 * @return UE_OK либо status stale/invalid/resource; ошибки C++ ловит внешний guarded. */
    ue_status execute(const ue_request &request, const QByteArray &payload, ue_event &reply);
/** @return Нет ли удерживаемых edit/Browse видов; shell не считается видом документа. */
    bool empty() const;
/** @param shell Заимствованная оболочка того же GUI-потока.
 * @return UE_OK либо ошибка привязки; ownership QObject не передаётся. */
    ue_status attachShell(MainWindow *shell);
/** @param handle Существующая проекция для обновления binding оболочки.
 * @return UE_OK либо UE_STALE_HANDLE; текста с диска не читает. */
    ue_status syncShell(ue_handle handle);
/** @param handle Существующая вкладка для активации без смены root/history. */
    void activateTab(ue_handle handle);

  private:
/** shell_ заимствует QObject, thread_ ограничивает affinity; channel_ — очередь,
 * views_/browse_ владеют ограниченным набором живых проекций. */
    QPointer<MainWindow> shell_;
    QThread *thread_;
/** Проверяет версионную metadata вкладки до изменения заголовка/команд. */
    ue_status updateTab(const ue_request &request, const QByteArray &payload);

    NativeEventChannel channel_;
    /** clipboard_ владеет максимум одним draft после разрешения Go. */
    std::unique_ptr<ClipboardTransfer> clipboard_;
    /** editBusy_ удерживается producer до подтверждения/восстановления проекции Go. */
    bool editBusy_ = false;
    std::unordered_map<ue_handle, std::unique_ptr<NativeDocument>> views_;
    std::unordered_map<ue_handle, std::unique_ptr<BrowseDocument>> browse_;
    /** Меняет только видимость widgets; request задаёт текущий/исходный handle. */
    ue_status filterSwap(const ue_request &request);
/** Создаёт draft Scintilla проекцию и связывает новый handle, не публикуя текст документа. */
    ue_status create(const ue_request &request, ue_event &reply);
/** Создаёт bounded readonly Browse вид с глобальными координатами. */
    ue_status createBrowse(const ue_request &request, ue_event &reply);
/** Выполняет только разрешённые команды чтения/стиля/навигации Browse. */
    ue_status executeBrowse(const ue_request &request, const QByteArray &payload, ue_event &reply);
};
} // namespace uniedit
#endif
