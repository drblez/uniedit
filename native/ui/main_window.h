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
class MainWindow final : public QMainWindow {
  public:
    explicit MainWindow(NativeEventSink sink);
    ~MainWindow() override;
    ue_status addView(ue_handle handle, uint64_t document, uint64_t revision, uint64_t generation,
                      QWidget *widget);
    void removeView(ue_handle handle);
    void bindView(ue_handle handle, uint64_t revision, uint64_t generation);
    void activateView(ue_handle handle);
    ue_status applyState(ue_handle handle, uint64_t capabilities, const QByteArray &payload);
    ue_status globalActions(uint64_t capabilities);
    ue_status openDialog();
    ue_status openPathDone(uint64_t token);
    ue_status cancelOpen();
    ue_status notice(const QByteArray &payload);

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
        bool dirty = false, readOnly = true;
    };
    NativeEventSink sink_;
    QTabWidget *tabs_;
    QLabel *format_, *position_, *mode_;
    uint64_t global_ = 0;
    FileDialog *files_;
    std::unordered_map<ue_handle, Tab> views_;
    std::unordered_map<uint64_t, QAction *> actions_;
    QAction *action(QMenu *menu, uint64_t id, const QString &title, const QKeySequence &key);
    ue_handle active() const;
    void refresh();
    void send(uint64_t action, ue_handle view = 0) noexcept;
};
} // namespace uniedit
#endif
