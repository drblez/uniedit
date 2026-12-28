#ifndef UNIEDIT_MAIN_WINDOW_H
#define UNIEDIT_MAIN_WINDOW_H
#include "scintilla_view.h"
#include <QKeySequence>
#include <QJsonObject>
#include <QMainWindow>
#include <QString>
#include <QTimer>
#include <unordered_map>
#include <vector>
#include <utility>
class QAction;
class QLabel;
class QMenu;
class QTabWidget;
namespace uniedit {
class FileDialog;
class Dialogs;
class ResultsPanel;
class SearchTransfer;
class BrowseNavigation;
class ColumnRuler;
class CommandBar;
class LineCommandGutter;
class StructureDock;
struct LineGutterFrame;
/**
 * Окно вкладок, меню и статуса; текст/undo принадлежат Go-модели и проекциям.
 * Все методы вызываются на GUI-потоке. QWidget-дети принадлежат QObject-дереву.
 */
class MainWindow final : public QMainWindow {
  public:
    /**
     * Создаёт оболочку без открытия пользовательских файлов.
     * @param sink Ограниченная очередь owned событий; владение payload переходит при UE_OK.
     */
    explicit MainWindow(NativeEventSink sink);
    /** Освобождает QObject-детей окна; не выполняет файловый drain/Wait. */
    ~MainWindow() override;
    /**
     * Добавляет готовый вид во вкладки.
     * @param handle Уникальный ненулевой handle controller.
     * @param document Логический ID документа Go.
     * @param revision Ревизия показанного root.
     * @param generation Поколение локальной WindowMap.
     * @param widget Заимствованный QWidget, становится ребёнком tabs.
     * @return UE_OK либо invalid/stale/resource; модель текста не меняется.
     */
    ue_status addView(ue_handle handle, uint64_t document, uint64_t revision, uint64_t generation,
                      QWidget *widget);
    /** @param handle Удаляемая регистрация; неизвестный handle ничего не меняет.
     * Удаляет вкладку из оболочки, освобождение самого вида выполняет controller. */
    void removeView(ue_handle handle);
    /** Обновляет binding существующего вида без чтения текста.
     * @param handle Зарегистрированный handle; неизвестный игнорируется.
     * @param revision Новая ревизия показанного root.
     * @param generation Новое поколение WindowMap. */
    void bindView(ue_handle handle, uint64_t revision, uint64_t generation);
    /** @param handle Handle вкладки для активации; неизвестный игнорируется.
     * Переключает текущий widget без мутации документа. */
    void activateView(ue_handle handle);
    /** Сохраняет место вкладки при подготовке перечитанного документа.
     * @param handle Готовая новая вкладка.
     * @param before Существующая старая вкладка, перед которой ставится новая.
     * @return UE_OK либо stale handle; текст/активность/содержимое не меняются. */
    ue_status moveViewBefore(ue_handle handle, ue_handle before);
    /**
     * Заменяет widget в той же вкладке, сохраняя её заголовок и активность.
     * @param oldHandle Прежний существующий вид, удаляется из registry окна.
     * @param handle Новый уникальный native handle.
     * @param document Логический ID того же документа.
     * @param revision Ревизия новой полностью загруженной проекции.
     * @param generation Поколение её WindowMap.
     * @param widget Новый QWidget; Qt tabs получает родительское владение.
     * @return UE_OK либо stale/invalid; старый widget удаляет controller.
     */
    ue_status replaceView(ue_handle oldHandle, ue_handle handle, uint64_t document,
                          uint64_t revision, uint64_t generation, QWidget *widget);
    /** Проверяет полную metadata до изменения заголовка/меню/статуса.
     * @param handle Существующий native вид.
     * @param capabilities Bitmask разрешённых действий Go.
     * @param payload Заимствованный TabState v1/v2/v3 с uint64 координатами и UTF-8 title.
     * @return UE_OK либо invalid/stale; ошибочный payload не применяется частично. */
    ue_status applyState(ue_handle handle, uint64_t capabilities, const QByteArray &payload);
    /** @param capabilities Маска New/Open/OpenEncoding/Cancel; прочие bits запрещены.
     * @return UE_OK либо UE_INVALID; обновляет только доступность глобальных команд. */
    ue_status globalActions(uint64_t capabilities);
    /** Открывает неблокирующий локальный файловый диалог.
     * @return UE_OK либо UE_BUSY при недоставленных ранее выбранных именах. */
    ue_status openDialog();
    /** @param token Точный кредит ранее доставленного имени файла.
     * @return UE_OK либо ошибка token; выдаёт следующий путь только после подтверждения. */
    ue_status openPathDone(uint64_t token);
    /** Отменяет файловый диалог и pending список имён.
     * @return UE_OK; Go-владелец отдельно отменяет подготовку уже открытого документа. */
    ue_status cancelOpen();
    /** @param payload Заимствованный UTF-8 plain-text статус без NUL.
     * @return UE_OK либо UE_INVALID; документ и история не изменяются. */
    ue_status notice(const QByteArray &payload);
    /** Показывает результат проверки и предлагает открыть официальный выпуск. */
    ue_status updateResult(uint64_t status, const QByteArray &payload);
    /** Открывает один неблокирующий запрос пользователя.
     * @param request Binding документа/окна и request_id для correlation результата.
     * @param payload Заимствованный UTF-8 текст/имя; файлового I/O здесь нет.
     * @return UE_OK либо busy/invalid/resource; результат доставляет event sink. */
    ue_status dialog(const ue_request &request, const QByteArray &payload);
    /** Закрывает открытый диалог с доставкой отмены. */
    void cancelDialog();
    /** Задаёт перенос вкладки после выбора bounded режима Go.
     * @param request Полный binding, arg0=0/1.
     * @return UE_OK либо invalid/stale/resource; текст и история не меняются. */
    ue_status wrapView(const ue_request &request);
    /** Выполняет global results command без обращения к документу.
     * @param kind State/Page/Close; @param arg0 ID для Close.
     * @param arg1 Store generation для Close; @param payload Проверяемая LE metadata/page.
     * @return UE_OK либо invalid/stale/resource; дискового I/O в GUI нет. */
    ue_status results(uint32_t kind, uint64_t arg0, uint64_t arg1, const QByteArray &payload);
    /** Выполняет query dialog/transfer command без файлового поиска.
     * @param request Binding/token/credit/cursor команды; @param payload Retry reason.
     * @param reply Получает owned metadata/query chunk после допуска.
     * @return UE_OK либо stale/invalid/resource/busy; pattern читается порциями. */
    ue_status searchQuery(const ue_request &request, const QByteArray &payload, ue_event &reply);

    /** Обновляет только глобальную полосу текущей вкладки.
     * @param request Проверенный binding, total/position и show flag.
     * @param payload Нормализованная uint64 позиция LE, без текста.
     * @return UE_OK либо invalid/stale; файлового I/O нет. */
    ue_status navigation(const ue_request &request, const QByteArray &payload);
    /** Обновляет Follow flags/status без чтения источника.
     * @param request Binding и arg0 bits follow/autoscroll.
     * @param payload Безопасный plain UTF-8 статус.
     * @return UE_OK либо invalid/stale; text/history не меняются. */
    ue_status browseState(const ue_request &request, const QByteArray &payload);
    /** Переключает display-only шкалу активной вкладки.
     * @param request Binding, arg0=show, arg1=unknown fragment origin.
     * @return UE_OK либо invalid/stale; root/history/selection не меняются. */
    ue_status columns(const ue_request &request);
    /** @param request Command transfer token/credit/cursor/outcome.
     * @param payload Безопасный статус; @param reply Owned UTF-8 chunk/ACK.
     * @return UE_OK либо protocol/busy/resource; root/history не меняются. */
    ue_status command(const ue_request &request,const QByteArray &payload,ue_event &reply);
    /** Выполняет transfer/metadata строковых команд.
     * @param request Binding/token/rows; @param payload Bounded metadata/status.
     * @param reply Owned chunk/ACK; @return UE_OK либо invalid/stale/resource. */
    ue_status lineCommands(const ue_request &request,const QByteArray &payload,ue_event &reply);
    /** Проверяет/применяет UI schema 1 либо снимает состояние оболочки.
     * @param request arg0 0 проверить, 1 применить, 2 прочитать, 3 упорядочить вкладки;
     * для чтения/порядка arg1 — начало страницы до 256 вкладок,
     * при применении arg1=1 восстанавливает геометрию/layout начального профиля.
     * @param payload JSON preferences; для чтения пустой; для порядка — массив строковых DocumentID.
     * @param reply При чтении получает owned JSON панелей/до 256 ID вкладок,
     * arg0 — активный документ, arg1 — общее число вкладок. Для записи необязателен.
     * @return UE_OK либо invalid; при конфликте прежние keys/panels сохранены. */
    ue_status profile(const ue_request &request,const QByteArray &payload,ue_event *reply=nullptr);
    /** Применяет bounded lazy page или очистку без document I/O.
     * @param kind STRUCTURE_PAGE/CLEAR; @param payload schema 1 metadata.
     * @return UE_OK либо invalid/stale/resource, полный DOM не создаётся. */
    ue_status structure(uint32_t kind,const QByteArray &payload);
  protected:
    /** Запрашивает закрытие через Go coordinator. @param event Заимствованное Qt событие GUI-потока. */
    void closeEvent(QCloseEvent *event) override;
    /** Проверяет только локальные file URLs. @param event Заимствованное Qt событие GUI-потока. */
    void dragEnterEvent(QDragEnterEvent *event) override;
    /** Поддерживает допустимый локальный drag. @param event Заимствованное Qt событие GUI-потока. */
    void dragMoveEvent(QDragMoveEvent *event) override;
    /** Передаёт локальные пути общему Open dispatcher. @param event Заимствованное Qt событие GUI-потока. */
    void dropEvent(QDropEvent *event) override;
/** @param watched Заимствованный QObject. @param event Qt событие GUI-потока.
 * @return Поглощено ли событие; переводит только локальную позицию, не выполняет I/O. */
    bool eventFilter(QObject *watched, QEvent *event) override;

  private:
    QJsonObject displaySettings_;
    QTimer displayTimer_;
    std::vector<QAction *> textActions_;
    void developmentActions(QMenu *menu);
    /** Проверяет настройки текста до записи профиля и применения. */
    static bool validDisplaySettings(const QJsonValue &value);
    /** Обновляет шрифт вкладок с учётом доступной области текста. */
    void updateDisplayFonts();
/** Tab хранит bounded preview состояния: widget/binding/capabilities и строки
 * title/encoding/eol/position/mode. Dirty/readOnly задают индикаторы, не историю. */
    struct Tab {
        QPointer<QWidget> widget;
        uint64_t document = 0, revision = 0, generation = 0, capabilities = 0;
        QString title, encoding, eol, position, mode;
        /** styling хранит безопасный enum состояния цвета до обновления вкладки. */
        uint8_t styling = 0, language = 0;
        /** nativePosition допускает точные локальные координаты только полного root. */
        bool nativePosition = false;
        /** Глобальные raw координаты независимы от int координат Qt. */
        uint64_t total = 0, offset = 0, normalized = 0;
        bool globalScroll = false;
        /** browseStatus/follow/autoscroll описывают только текущий SourceRoot. */
        QString browseStatus;
        bool follow = false, autoscroll = false;
        bool dirty = false, readOnly = true;
        /** columns/unknownColumns — display-only состояние вкладки. */
        bool columns = false, unknownColumns = false;
        /** wrap — визуальная настройка до закрытия вкладки, не формат файла. */
        bool wrap = false;
        /** Исходные строки только полностью подтверждённого текущего viewport. */
        std::vector<std::pair<uint64_t,uint64_t>> sourceRows;
        uint64_t sourceRowsGeneration=0,sourceRowsRevision=0;
    };
    /** defaults_ сохраняет platform сочетания до любого пользовательского override. */
    std::unordered_map<uint64_t,QKeySequence> defaults_;
/** sink_ принимает owned события, tabs_ владеет только QWidget представлениями. */
    NativeEventSink sink_;
    QTabWidget *tabs_;
    /** ruler_ принадлежит central widget, хранит только геометрию. */
    ColumnRuler *ruler_;
    /** command_ владеет только текущим сеансом ввода, не документом. */
    CommandBar *command_;
    /** gutter_ хранит только primary строковые метки текущего сеанса. */
    LineCommandGutter *gutter_;
    /** lineFrame получает source IDs из подтверждённой карты, не читая файл. */
    LineGutterFrame lineFrame()const;
    /** navigation_ принадлежит central widget и не хранит текст. */
    BrowseNavigation *navigation_;
/** format_/position_/mode_ — QObject status labels; global_ хранит глобальную маску действий, files_ — picker owner. */
    QLabel *format_, *position_, *mode_;
    uint64_t global_ = 0;
    FileDialog *files_;
    /** dialogs_ принадлежит QObject-дереву окна, сохраняет недоставленный выбор. */
    Dialogs *dialogs_;
    /** results_ принадлежит QObject-дереву окна и не владеет дисковыми наборами. */
    ResultsPanel *results_;
    /** structure_ владеет только текущей bounded страницей, не XML/JSON DOM. */
    StructureDock *structure_;
    /** query_ удерживает единственный native query document до done/cancel Go. */
    SearchTransfer *query_;
/** views_ связывает только живые вкладки; actions_ — QObject menu actions, не команды ОС. */
    std::unordered_map<ue_handle, Tab> views_;
    std::unordered_map<uint64_t, QAction *> actions_;
    QMenu *languageMenu_;
    /** Создаёт меню встроенных языков подсветки. */
    void languageActions();
/** action создаёт QObject menu action и направляет его ID в общий Go dispatcher. */
    QAction *action(QMenu *menu, uint64_t id, const QString &title, const QKeySequence &key);
/** active возвращает native handle текущей вкладки либо ноль. */
    ue_handle active() const;
/** contextHelp показывает справку по виджету в фокусе с текущими сочетаниями меню. */
    void contextHelp();
/** refresh обновляет status/actions/ruler активной вкладки без чтения документа. */
    void refresh();
    /** Создаёт подменю JSON и JSON Lines; все операции идут в общий Go dispatcher.
     * @param structure Меню «Структура», которому принадлежат подменю. */
    void jsonActions(QMenu *structure);
    /** Создаёт подменю XML, передающее только ID/binding в общий Go dispatcher.
     * @param structure Меню «Структура», которому принадлежит подменю. */
    void xmlActions(QMenu *structure);
/** send публикует numeric действие текущего binding; noexcept граница скрывает исключения. */
    ue_status send(uint64_t action, ue_handle view = 0, uint64_t argument = 0) noexcept;
    /** Публикует действие пользователя; при UE_BUSY удерживает его до кредита очереди.
     * @param action ID действия; @param view Вкладка либо ноль для активной. */
    void trigger(uint64_t action, ue_handle view = 0, uint64_t argument = 0);
    /** actionRetry_ повторяет доставку одного удержанного heldAction_/heldView_. */
    QTimer actionRetry_;
    uint64_t heldAction_ = 0, heldArgument_ = 0;
    ue_handle heldView_ = 0;
    bool actionHeld_ = false;
};
} // namespace uniedit
#endif
