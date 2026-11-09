#ifndef UNIEDIT_MAIN_WINDOW_H
#define UNIEDIT_MAIN_WINDOW_H
#include "scintilla_view.h"
#include <QKeySequence>
#include <QMainWindow>
#include <QString>
#include <unordered_map>
class QAction;
class QLabel;
class QMenu;
class QTabWidget;
namespace uniedit {
class FileDialog;
class Dialogs;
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
     * @param payload Заимствованный TabState v1/v2 с uint64 координатами и UTF-8 title.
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
    /** Открывает один неблокирующий запрос пользователя.
     * @param request Binding документа/окна и request_id для correlation результата.
     * @param payload Заимствованный UTF-8 текст/имя; файлового I/O здесь нет.
     * @return UE_OK либо busy/invalid/resource; результат доставляет event sink. */
    ue_status dialog(const ue_request &request, const QByteArray &payload);
    /** Закрывает открытый диалог с доставкой отмены. */
    void cancelDialog();

  protected:
    void closeEvent(QCloseEvent *event) override;
    void dragEnterEvent(QDragEnterEvent *event) override;
    void dragMoveEvent(QDragMoveEvent *event) override;
    void dropEvent(QDropEvent *event) override;
    bool eventFilter(QObject *watched, QEvent *event) override;

  private:
    struct Tab {
        QPointer<QWidget> widget;
        uint64_t document = 0, revision = 0, generation = 0, capabilities = 0;
        QString title, encoding, eol, position, mode;
        /** styling хранит безопасный enum состояния цвета до обновления вкладки. */
        uint8_t styling = 0;
        /** nativePosition допускает точные локальные координаты только полного root. */
        bool nativePosition = false;
        bool dirty = false, readOnly = true;
    };
    NativeEventSink sink_;
    QTabWidget *tabs_;
    QLabel *format_, *position_, *mode_;
    uint64_t global_ = 0;
    FileDialog *files_;
    /** dialogs_ принадлежит QObject-дереву окна, сохраняет недоставленный выбор. */
    Dialogs *dialogs_;
    std::unordered_map<ue_handle, Tab> views_;
    std::unordered_map<uint64_t, QAction *> actions_;
    QAction *action(QMenu *menu, uint64_t id, const QString &title, const QKeySequence &key);
    ue_handle active() const;
    void refresh();
    void send(uint64_t action, ue_handle view = 0) noexcept;
};
} // namespace uniedit
#endif
