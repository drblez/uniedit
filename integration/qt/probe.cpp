// go:build integration

#include "ScintillaEditBase.h"
#include <QApplication>
#include <QComboBox>
#include <QDialog>
#include <QInputDialog>
#include <QInputMethodEvent>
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
        if (auto *window = dynamic_cast<uniedit::MainWindow *>(widget))
            return window;
    return nullptr;
}
} // namespace
extern "C" int ue_probe_drop_local(const char *path) {
    if (!path || !QCoreApplication::instance())
        return 0;
    const QString owned = QString::fromUtf8(path);
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [owned] {
            if (auto *window = mainShell()) {
                QMimeData mime;
                mime.setUrls({QUrl::fromLocalFile(owned)});
                QDragEnterEvent enter(QPointF(10, 10), Qt::CopyAction, &mime, Qt::LeftButton,
                                      Qt::NoModifier);
                QApplication::sendEvent(window, &enter);
                if (!enter.isAccepted())
                    return;
                QDropEvent drop(QPointF(10, 10), Qt::CopyAction, &mime, Qt::LeftButton,
                                Qt::NoModifier);
                QApplication::sendEvent(window, &drop);
            }
        },
        Qt::QueuedConnection);
}
extern "C" int ue_probe_sample_tabs() {
    if (!QCoreApplication::instance())
        return 0;
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [] {
            if (auto *window = mainShell())
                if (auto *tabs = window->findChild<QTabWidget *>(QStringLiteral("document-tabs")))
                    shellTabs.store(tabs->count());
        },
        Qt::QueuedConnection);
}
extern "C" int ue_probe_tabs() { return shellTabs.load(); }
extern "C" int ue_probe_close_tab(int index) {
    if (!QCoreApplication::instance())
        return 0;
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [index] {
            if (auto *window = mainShell())
                if (auto *tabs = window->findChild<QTabWidget *>(QStringLiteral("document-tabs")))
                    QMetaObject::invokeMethod(tabs, "tabCloseRequested", Qt::DirectConnection,
                                              Q_ARG(int, index));
        },
        Qt::QueuedConnection);
}

// Эти probes только ставят работу на GUI thread; синхронного QWidget доступа из Go нет.
#include <QAction>
namespace {
std::atomic<uint64_t> activeEditorHandle{0};
}
extern "C" int ue_probe_active_editor() {
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [] {
            activeEditorHandle.store(0);
            if (auto *window = mainShell())
                if (auto *tabs = window->findChild<QTabWidget *>(QStringLiteral("document-tabs")))
                    if (auto *widget = tabs->currentWidget())
                        activeEditorHandle.store(widget->property("uniedit-view").toULongLong());
        },
        Qt::QueuedConnection);
}
extern "C" uint64_t ue_probe_editor_handle() { return activeEditorHandle.load(); }
extern "C" int ue_probe_action(uint64_t id) {
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [id] {
            if (auto *window = mainShell())
                if (auto *action =
                        window->findChild<QAction *>(QStringLiteral("action-%1").arg(id)))
                    action->trigger();
        },
        Qt::QueuedConnection);
}
#include <QClipboard>
namespace {
std::atomic<bool> clipboardMatched{false};
}
extern "C" int ue_probe_clipboard_matches(const char *text) {
    if (!text)
        return 0;
    const QString owned = QString::fromUtf8(text);
    clipboardMatched.store(false);
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [owned] { clipboardMatched.store(QApplication::clipboard()->text() == owned); },
        Qt::QueuedConnection);
}
extern "C" int ue_probe_clipboard_matched() { return clipboardMatched.load(); }
extern "C" int ue_probe_set_clipboard(const char *text) {
    if (!text)
        return 0;
    const QString owned = QString::fromUtf8(text);
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(), [owned] { QApplication::clipboard()->setText(owned); },
        Qt::QueuedConnection);
}
#include <QFileDialog>
#include <QFileInfo>
#include <QInputDialog>
#include <QLineEdit>
#include <QMessageBox>
#include <QPushButton>
namespace {
std::atomic<bool> dialogAnswered{false};
}
extern "C" int ue_probe_answer_dialog(uint64_t choice, const char *text) {
    const QString owned = text ? QString::fromUtf8(text) : QString();
    dialogAnswered.store(false);
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [choice, owned] {
            for (auto *widget : QApplication::topLevelWidgets()) {
                if (!widget->isVisible())
                    continue;
                if (auto *picker = qobject_cast<QFileDialog *>(widget)) {
                    if (picker->objectName() != QStringLiteral("uniedit-save-dialog") &&
                        picker->objectName() != QStringLiteral("open-local-files"))
                        continue;
                    if (choice) {
                        picker->setDirectory(QFileInfo(owned).absolutePath());
                        picker->selectFile(QFileInfo(owned).fileName());
                        if (auto *edit =
                                picker->findChild<QLineEdit *>(QStringLiteral("fileNameEdit")))
                            edit->setText(QFileInfo(owned).fileName());
                        QMetaObject::invokeMethod(picker, "accept", Qt::DirectConnection);
                    } else
                        picker->reject();
                    dialogAnswered.store(!picker->isVisible());
                    return;
                }
                if (auto *input = qobject_cast<QInputDialog *>(widget)) {
                    if (input->objectName() != QStringLiteral("uniedit-input-dialog"))
                        continue;
                    if (choice) {
                        if (auto *combo = input->findChild<QComboBox *>())
                            combo->setCurrentIndex(int(choice) - 1);
                        input->accept();
                    } else
                        input->reject();
                    dialogAnswered.store(true);
                    return;
                }
                if (auto *box = qobject_cast<QMessageBox *>(widget)) {
                    if (box->objectName() != QStringLiteral("uniedit-choice-dialog"))
                        continue;
                    if (box->standardButtons().testFlag(QMessageBox::Save)) {
                        auto button = choice == 1   ? QMessageBox::Save
                                      : choice == 2 ? QMessageBox::Discard
                                                    : QMessageBox::Cancel;
                        if (auto *target = box->button(button))
                            target->click();
                    } else if (choice == 0)
                        box->reject();
                    else {
                        // Custom conflict buttons вставлены в порядке copy/reload/overwrite.
                        const QString label = choice == 1
                                                  ? QStringLiteral("Сохранить отдельную копию")
                                              : choice == 2 ? QStringLiteral("Перечитать файл")
                                                            : QStringLiteral("Перезаписать");
                        for (auto *button : box->buttons())
                            if (button->text() == label) {
                                button->click();
                                break;
                            }
                    }
                    dialogAnswered.store(true);
                    return;
                }
            }
        },
        Qt::QueuedConnection);
}
extern "C" int ue_probe_dialog_answered() { return dialogAnswered.load(); }
extern "C" int ue_probe_position(uint64_t handle, uint64_t anchor, uint64_t caret, uint64_t line,
                                 uint64_t xOffset) {
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [=] {
            if (auto *editor = findView(handle)) {
                editor->send(SCI_SETSEL, anchor, caret);
                editor->send(SCI_SETFIRSTVISIBLELINE, line);
                editor->send(SCI_SETXOFFSET, xOffset);
            }
        },
        Qt::QueuedConnection);
}
#include <QCheckBox>
namespace {
std::atomic<uint64_t> selectionAnchor{0}, selectionCaret{0};
}
extern "C" int ue_probe_find_dialog(const char *pattern, const char *replacement, int matchCase,
                                    int word) {
    const QString p = QString::fromUtf8(pattern), r = QString::fromUtf8(replacement);
    dialogAnswered.store(false);
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [=] {
            for (auto *widget : QApplication::topLevelWidgets()) {
                auto *dialog = qobject_cast<QDialog *>(widget);
                if (!dialog || !dialog->isVisible() ||
                    dialog->objectName() != QStringLiteral("uniedit-find-dialog"))
                    continue;
                dialog->findChild<QLineEdit *>(QStringLiteral("find-pattern"))->setText(p);
                dialog->findChild<QLineEdit *>(QStringLiteral("find-replacement"))->setText(r);
                for (auto *box : dialog->findChildren<QCheckBox *>())
                    box->setChecked(box->text().contains(QStringLiteral("регистр")) ? matchCase
                                                                                    : word);
                dialog->accept();
                dialogAnswered.store(true);
                return;
            }
        },
        Qt::QueuedConnection);
}
extern "C" int ue_probe_sample_selection(uint64_t handle) {
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [=] {
            if (auto *editor = findView(handle)) {
                selectionAnchor.store(editor->send(SCI_GETANCHOR));
                selectionCaret.store(editor->send(SCI_GETCURRENTPOS));
            }
        },
        Qt::QueuedConnection);
}
extern "C" uint64_t ue_probe_anchor() { return selectionAnchor.load(); }
extern "C" uint64_t ue_probe_caret() { return selectionCaret.load(); }
namespace {
std::atomic<uint64_t> lastSampledStyle{0};
}
extern "C" int ue_probe_sample_style(uint64_t handle, uint64_t offset) {
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [=] {
            if (auto *editor = findView(handle))
                lastSampledStyle.store(editor->send(SCI_GETSTYLEAT, offset));
        },
        Qt::QueuedConnection);
}
extern "C" uint64_t ue_probe_style() { return lastSampledStyle.load(); }
#include <QLabel>
namespace {
std::atomic<bool> styleDisabledShown{false};
}
extern "C" int ue_probe_style_disabled() {
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [] {
            if (auto *window = mainShell())
                if (auto *label = window->findChild<QLabel *>(QStringLiteral("document-mode")))
                    styleDisabledShown.store(
                        label->text().contains(QStringLiteral("Цвет выключен")));
        },
        Qt::QueuedConnection);
}
extern "C" int ue_probe_style_disabled_shown() { return styleDisabledShown.load(); }

/** Отправляет реальный IME commit на Qt-потоке; текст принадлежит queued lambda. */
extern "C" int ue_probe_commit_ime(uint64_t handle, const char *text) {
    if (!QCoreApplication::instance() || !text)
        return 0;
    const auto value = QString::fromUtf8(text);
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [handle, value] {
            if (auto *view = findView(handle)) {
                QInputMethodEvent event;
                event.setCommitString(value);
                QCoreApplication::sendEvent(view, &event);
            }
        },
        Qt::QueuedConnection);
}

/** Отправляет Ctrl-сочетание на GUI-потоке для проверки native маршрутизации. */
extern "C" int ue_probe_shortcut(uint64_t handle, uint32_t key) {
    if (!QCoreApplication::instance() || key > 127)
        return 0;
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [handle, key] {
            if (auto *view = findView(handle))
                QTest::keyClick(view, Qt::Key(key), Qt::ControlModifier);
        },
        Qt::QueuedConnection);
}

namespace {
/** navigationDocument содержит только address идентичности native Document теста. */
std::atomic<uint64_t> navigationDocument{0};
} // namespace
/** Ставит реальную клавишу навигации в GUI очередь, не вызывая Go action напрямую. */
extern "C" int ue_probe_navigation(uint64_t handle, uint32_t key, uint32_t modifiers) {
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [=] {
            if (auto *view = findView(handle))
                QTest::keyClick(view, Qt::Key(key), Qt::KeyboardModifiers(modifiers));
        },
        Qt::QueuedConnection);
}
/** Снимает pointer текущей видимой Document; draft в результат не попадает. */
extern "C" int ue_probe_sample_document(uint64_t handle) {
    navigationDocument.store(0);
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [=] {
            if (auto *view = findView(handle))
                navigationDocument.store(uint64_t(view->send(SCI_GETDOCPOINTER)));
        },
        Qt::QueuedConnection);
}
extern "C" uint64_t ue_probe_document() { return navigationDocument.load(); }
