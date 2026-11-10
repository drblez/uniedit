#include "application.h"
#include "bridge_internal.h"
#include "main_window.h"
#include <QAction>
#include <QApplication>
#include <QCloseEvent>
#include <QLabel>
#include <QMainWindow>
#include <QMenuBar>
#include <QStatusBar>
#include <QTimer>
#include <atomic>

namespace uniedit {
namespace {
/** Application ловит исключения Qt notify, сохраняя только безопасный status и заранее созданный таймер выхода. */
class Application final : public QApplication {
/** failure_ хранит первый отказ dispatch; failurePoll_ завершает event loop без аллокации из catch. */
    std::atomic<ue_status> failure_{UE_OK};
    QTimer failurePoll_;

  public:
/** Конструктор private реализации задаёт Qt identity и таймер проверки безопасного отказа. */
    Application(int &argc, char **argv) : QApplication(argc, argv) {
        setApplicationName(QStringLiteral("UniEdit"));
        setOrganizationName(QStringLiteral("UniEdit"));
        // Таймер выделен заранее: catch не аллоцирует событие/строку/стек.
        failurePoll_.setInterval(50);
        QObject::connect(&failurePoll_, &QTimer::timeout, this, [this] {
            if (failure_.load() != UE_OK)
                QCoreApplication::exit(70);
        });
        failurePoll_.start();
    }
/** notify не выпускает исключение из Qt dispatch; первый ресурсный/прочий сбой завершает loop. */
    bool notify(QObject *receiver, QEvent *event) override {
        try {
            return QApplication::notify(receiver, event);
        } catch (const std::bad_alloc &) {
            ue_status expected = UE_OK;
            failure_.compare_exchange_strong(expected, UE_RESOURCE);
        } catch (...) {
            ue_status expected = UE_OK;
            failure_.compare_exchange_strong(expected, UE_EXCEPTION);
        }
        return false;
    }
/** result возвращает атомарный первый исход dispatch. */
    ue_status result() const noexcept { return failure_.load(); }
};
} // namespace
QApplication *createApplication(int &argc, char **argv) { return new Application(argc, argv); }
QWidget *createShell(NativeEventSink sink) { return new MainWindow(std::move(sink)); }
ue_status applicationResult(QApplication *application) noexcept {
    const auto *owned = dynamic_cast<Application *>(application);
    return owned ? owned->result() : UE_OK;
}
} // namespace uniedit
