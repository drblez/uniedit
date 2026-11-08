// go:build integration

#include "ScintillaEditBase.h"
#include <QApplication>
#include <QDialog>
#include <QMetaObject>
#include <QPointer>
#include <QScopeGuard>
#include <QTimer>
#include <QtTest/QTest>
#include <algorithm>
#include <atomic>
#include <chrono>
#include <cstdint>

namespace {
std::atomic<uint64_t> lastBeat{0}, maxGap{0}, beats{0};
std::atomic<bool> modalScheduled{false}, modalActive{false};
QPointer<QTimer> watchTimer;
uint64_t nowNS() {
    return uint64_t(std::chrono::duration_cast<std::chrono::nanoseconds>(
                        std::chrono::steady_clock::now().time_since_epoch())
                        .count());
}
ScintillaEditBase *findView(uint64_t handle) {
    const auto name = QStringLiteral("uniedit-editor-%1").arg(handle);
    for (auto *widget : QApplication::topLevelWidgets()) {
        if (widget->objectName() == name)
            return qobject_cast<ScintillaEditBase *>(widget);
        if (auto *editor =
                widget->findChild<ScintillaEditBase *>(name, Qt::FindChildrenRecursively))
            return editor;
    }
    return nullptr;
}
} // namespace
extern "C" int ue_probe_watch_start() {
    if (!QCoreApplication::instance())
        return 0;
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [] {
            delete watchTimer.data();
            lastBeat.store(nowNS());
            maxGap.store(0);
            beats.store(0);
            auto *timer = new QTimer(QCoreApplication::instance());
            watchTimer = timer;
            timer->setInterval(16);
            QObject::connect(timer, &QTimer::timeout, timer, [] {
                const auto now = nowNS();
                const auto previous = lastBeat.exchange(now);
                maxGap.store(std::max(maxGap.load(), now - previous));
                ++beats;
            });
            timer->start();
        },
        Qt::QueuedConnection);
}
extern "C" uint64_t ue_probe_max_gap_ns() {
    const auto previous = lastBeat.load();
    return previous ? std::max(maxGap.load(), nowNS() - previous) : 0;
}
extern "C" uint64_t ue_probe_heartbeats() { return beats.load(); }
extern "C" int ue_probe_modal_active() { return modalActive.load(); }
extern "C" int ue_probe_modal(uint32_t milliseconds) {
    if (!QCoreApplication::instance() || milliseconds < 5001 || milliseconds > 6000 ||
        modalScheduled.exchange(true))
        return 0;
    const auto queued = QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [milliseconds] {
            const auto cleanup = qScopeGuard([] {
                modalActive.store(false);
                modalScheduled.store(false);
            });
            QDialog dialog;
            QTimer timer;
            timer.setSingleShot(true);
            timer.setTimerType(Qt::PreciseTimer);
            timer.setInterval(int(milliseconds));
            QObject::connect(&timer, &QTimer::timeout, &dialog, &QDialog::accept);
            modalActive.store(true);
            timer.start();
            dialog.exec();
        },
        Qt::QueuedConnection);
    if (!queued)
        modalScheduled.store(false);
    return queued;
}
extern "C" int ue_probe_type(uint64_t handle, uint32_t character) {
    if (!QCoreApplication::instance() || character > 127)
        return 0;
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [handle, character] {
            if (auto *view = findView(handle))
                QTest::keyClicks(view, QString(QChar(ushort(character))));
        },
        Qt::QueuedConnection);
}
extern "C" int ue_probe_paint(uint64_t handle) {
    if (!QCoreApplication::instance())
        return 0;
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [handle] {
            if (auto *view = findView(handle))
                view->viewport()->repaint();
        },
        Qt::QueuedConnection);
}

// Управление настоящей оболочкой из integration harness; всё QWidget I/O на Qt.
#include "main_window.h"
#include <QDragEnterEvent>
#include <QDropEvent>
#include <QMimeData>
#include <QTabWidget>
#include <QUrl>
namespace {
std::atomic<int> shellTabs{-1};
uniedit::MainWindow *mainShell() {
    for (auto *widget : QApplication::topLevelWidgets())
        if (auto *window = dynamic_cast<uniedit::MainWindow *>(widget)) return window;
    return nullptr;
}
}
extern "C" int ue_probe_drop_local(const char *path) {
    if (!path || !QCoreApplication::instance()) return 0;
    const QString owned = QString::fromUtf8(path);
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [owned] {
        if (auto *window=mainShell()) {
            QMimeData mime;mime.setUrls({QUrl::fromLocalFile(owned)});
            QDragEnterEvent enter(QPointF(10,10),Qt::CopyAction,&mime,Qt::LeftButton,Qt::NoModifier);
            QApplication::sendEvent(window,&enter);
            if (!enter.isAccepted()) return;
            QDropEvent drop(QPointF(10,10),Qt::CopyAction,&mime,Qt::LeftButton,Qt::NoModifier);
            QApplication::sendEvent(window,&drop);
        }
    },Qt::QueuedConnection);
}
extern "C" int ue_probe_sample_tabs() {
    if (!QCoreApplication::instance()) return 0;
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [] {
        if (auto *window=mainShell())
            if (auto *tabs=window->findChild<QTabWidget *>(QStringLiteral("document-tabs"))) shellTabs.store(tabs->count());
    },Qt::QueuedConnection);
}
extern "C" int ue_probe_tabs() { return shellTabs.load(); }
extern "C" int ue_probe_close_tab(int index) {
    if (!QCoreApplication::instance()) return 0;
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [index] {
        if (auto *window=mainShell())
            if (auto *tabs=window->findChild<QTabWidget *>(QStringLiteral("document-tabs")))
                QMetaObject::invokeMethod(tabs,"tabCloseRequested",Qt::DirectConnection,Q_ARG(int,index));
    },Qt::QueuedConnection);
}
