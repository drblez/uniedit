#include "application.h"
#include "bridge_internal.h"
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
class Application final : public QApplication {
    std::atomic<ue_status> failure_{UE_OK};
    QTimer failurePoll_;

  public:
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
    ue_status result() const noexcept {
        return failure_.load();
    }
};
class Shell final : public QMainWindow {
    NativeEventSink sink_;

  public:
    explicit Shell(NativeEventSink sink) : sink_(std::move(sink)) {
        setObjectName(QStringLiteral("uniedit-main-window"));
        setWindowTitle(QStringLiteral("UniEdit"));
        resize(1100, 760);
        auto *empty = new QLabel(QStringLiteral("UniEdit"), this);
        empty->setAlignment(Qt::AlignCenter);
        setCentralWidget(empty);
        auto *file = menuBar()->addMenu(QStringLiteral("Файл"));
        auto *exit = file->addAction(QStringLiteral("Выход"));
        exit->setShortcut(QKeySequence::Quit);
        QObject::connect(exit, &QAction::triggered, this, [this] { close(); });
        statusBar()->showMessage(QStringLiteral("Готово"));
    }

  protected:
    void closeEvent(QCloseEvent *event) override {
        const auto status = guarded([&]() -> ue_status {
            ue_event request{};
            request.kind = UE_EVENT_ACTION;
            request.arg0 = UE_ACTION_CLOSE;
            return sink_(request);
        });
        if (status != UE_OK)
            QApplication::beep();
        // Контроллер Go сначала завершит диалоги/защиту/worker drain.
        event->ignore();
    }
};
} // namespace
QApplication *createApplication(int &argc, char **argv) {
    return new Application(argc, argv);
}
QWidget *createShell(NativeEventSink sink) {
    return new Shell(std::move(sink));
}
ue_status applicationResult(QApplication *application) noexcept {
    const auto *owned = dynamic_cast<Application *>(application);
    return owned ? owned->result() : UE_OK;
}
} // namespace uniedit
