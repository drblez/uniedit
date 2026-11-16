// go:build integration

#include "ScintillaEditBase.h"
#include "big_file_view.h"
#include <QApplication>
#include <QMenu>
#include <QKeySequenceEdit>
#include <QTableWidget>
#include <QTabWidget>
#include <QAbstractScrollArea>
#include <QScrollBar>
#include <QComboBox>
#include <QDialog>
#include <QInputMethodEvent>
#include <QMetaObject>
#include <QPointer>
#include <QPlainTextEdit>
#include <QPushButton>
#include <QTableView>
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
        if (auto *browse = dynamic_cast<uniedit::BigFileView *>(widget->findChild<QWidget *>(
                QStringLiteral("uniedit-browse-%1").arg(handle))))
            if (auto *editor = browse->wrappedEditor()) return editor;
    }
    return nullptr;
}
} // namespace
namespace {
// wrapSample публикует согласованный результат GUI-пробы по token после полей.
std::atomic<uint64_t> wrapSample[8]{};
}
/** Снимает параметры активной проекции после необязательного resize.
 * @param token Номер завершения, публикуемый последним.
 * @param width Положительная ширина окна либо 0 для сохранения размера.
 * @return Принята ли работа очередью GUI; поля читаются после совпадения token. */
extern "C" int ue_probe_wrap_sample(uint64_t token, int width) {
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [=] {
        for (auto *window : QApplication::topLevelWidgets()) {
            auto *tabs = window->findChild<QTabWidget *>(QStringLiteral("document-tabs"));
            if (!tabs || !tabs->currentWidget()) continue;
            if (width > 0) window->resize(width, 700);
            auto *widget = tabs->currentWidget();
            const auto handle = widget->property("uniedit-view").toULongLong();
            auto *editor = findView(handle);
            wrapSample[1] = handle;
            wrapSample[2] = editor ? editor->send(SCI_GETWRAPMODE) : 0;
            wrapSample[3] = editor ? editor->send(SCI_GETLENGTH) : 0;
            wrapSample[4] = editor ? editor->send(SCI_WRAPCOUNT, 0) : 0;
            wrapSample[5] = editor ? editor->send(SCI_GETLINECOUNT) : 0;
            wrapSample[6] = editor ? editor->send(SCI_GETMARGINWIDTHN, 0) : 0;
            wrapSample[7] = widget->property("uniedit-autoscroll").toBool();
            wrapSample[0] = token;
            return;
        }
    }, Qt::QueuedConnection);
}
/** @param field Индекс поля 0..7; 7 содержит auto-scroll. @return Копия поля без доступа к QObject. */
extern "C" uint64_t ue_probe_wrap_field(int field) {
    return field >= 0 && field < 8 ? wrapSample[field].load() : 0;
}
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
/** Последняя законченная проба tab/scroll/paint; содержимого текста нет. */
std::atomic<uint64_t> uiProbeFinished{0};
uniedit::MainWindow *mainShell() {
    for (auto *widget : QApplication::topLevelWidgets())
        if (auto *window = dynamic_cast<uniedit::MainWindow *>(widget))
            return window;
    return nullptr;
}
} // namespace
/** Делает обычное переключение вкладки, прокрутку и repaint на GUI-потоке.
 * @param token Уникальный номер пробы; публикуется после repaint.
 * @param tab Нулевой номер вкладки документа.
 * @param delta Знаковое число строк обычной прокрутки Scintilla.
 * @return Ненулевой результат принятия callback в Qt очередь, не подтверждение paint. */
extern "C" int ue_probe_tab_scroll(uint64_t token,int tab,int delta) {
    return QMetaObject::invokeMethod(QCoreApplication::instance(),[=]{
        uiProbeFinished.store(token | (uint64_t(1) << 63));
        if(auto *shell=mainShell())if(auto *tabs=shell->findChild<QTabWidget *>(QStringLiteral("document-tabs"))){
            if(tab<0||tab>=tabs->count())return;
            tabs->setCurrentIndex(tab);
            auto *widget=tabs->currentWidget();
            auto *editor=qobject_cast<ScintillaEditBase *>(widget);
            if(!editor)editor=widget->findChild<ScintillaEditBase *>();
            if(editor){
                editor->send(SCI_LINESCROLL,0,delta);
                editor->viewport()->repaint();
            }else if(auto *browse=qobject_cast<QAbstractScrollArea *>(widget)){
                browse->verticalScrollBar()->setValue(browse->verticalScrollBar()->value()+delta);
                browse->viewport()->repaint();
            }else return;
            uiProbeFinished.store(token);
        }
    },Qt::QueuedConnection);
}
/** @return Token последнего завершённого tab/scroll/repaint без QObject доступа. */
extern "C" uint64_t ue_probe_ui_finished(){return uiProbeFinished.load();}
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
                QDragEnterEvent enter(QPoint(10, 10), Qt::CopyAction, &mime, Qt::LeftButton,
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
// actionReady содержит только GUI-снимок доступности команды запуска.
std::atomic<bool> actionReady{false};
}
/** @param id Номер проверяемого действия. @return Принята ли GUI-проба. */
extern "C" int ue_probe_action_ready(uint64_t id) {
    actionReady.store(false);
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [=] {
        if (auto *window = mainShell())
            if (auto *action = window->findChild<QAction *>(QStringLiteral("action-%1").arg(id)))
                actionReady.store(action->isEnabled());
    }, Qt::QueuedConnection);
}
/** @return Доступна ли команда по последней завершённой GUI-пробе. */
extern "C" int ue_probe_action_is_ready() { return actionReady.load(); }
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
#include <QLineEdit>
#include <QPushButton>
namespace {
std::atomic<bool> dialogAnswered{false};
/** Вводит значение в поле панели ISPF и нажимает Enter. QLineEdit не принимает
 * Enter, событие доходит до панели, и она выполняет клавишу Enter, как при вводе
 * с клавиатуры. */
void submitField(QLineEdit *field, const QString &value) {
    field->setText(value);
    QTest::keyClick(field, Qt::Key_Return);
}
}
/** Отвечает на панель ISPF тем же вводом, что и пользователь: файловая панель —
 * путь в поле «Имя файла» и Enter; панель выбора — щелчок по пункту choice-N;
 * выбор кодировки — номер в поле «Выбор ===>» и Enter; ввод значения — текст
 * в поле input-value и Enter. Нулевой choice — клавиша F12 любой панели.
 * Ответ засчитывается, когда панель закрылась: неверный путь или номер оставляет
 * её открытой с сообщением в строке 2. */
extern "C" int ue_probe_answer_dialog(uint64_t choice, const char *text) {
    const QString owned = text ? QString::fromUtf8(text) : QString();
    dialogAnswered.store(false);
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [choice, owned] {
            for (auto *widget : QApplication::topLevelWidgets()) {
                auto *panel = qobject_cast<QDialog *>(widget);
                if (!panel || !panel->isVisible())
                    continue;
                const QString name = panel->objectName();
                if (name != QStringLiteral("uniedit-save-dialog") && name != QStringLiteral("uniedit-lua-dialog") && name != QStringLiteral("open-local-files") &&
                    name != QStringLiteral("uniedit-choice-dialog") && name != QStringLiteral("uniedit-input-dialog"))
                    continue;
                if (!choice)
                    panel->findChild<QPushButton *>(QStringLiteral("key-f12"))->click();
                else if (auto *file = panel->findChild<QLineEdit *>(QStringLiteral("file-name")))
                    submitField(file, owned);
                else if (auto *value = panel->findChild<QLineEdit *>(QStringLiteral("input-value")))
                    submitField(value, owned);
                else if (name == QStringLiteral("uniedit-input-dialog"))
                    submitField(panel->findChild<QLineEdit *>(QStringLiteral("choice-field")), QString::number(choice));
                else
                    panel->findChild<QPushButton *>(QStringLiteral("choice-%1").arg(choice))->click();
                dialogAnswered.store(!panel->isVisible());
                return;
            }
        },
        Qt::QueuedConnection);
}
extern "C" int ue_probe_dialog_answered() { return dialogAnswered.load(); }

namespace {
/** Отдельный ответ stale-панели не смешивается с фоновым уведомлением о файле. */
std::atomic<bool> staleAnswered{false};
/** Ищет текст собственной панели подтверждения, без произвольного доступа к desktop. */
QString promptText(QDialog *panel) {
    if (auto *text = panel->findChild<QPlainTextEdit *>(QStringLiteral("ispf-text")))
        return text->toPlainText();
    return {};
}
/** Отменяет только известное уведомление об умышленно изменённом файле fixture. */
bool cancelExternalPanel() {
    for (auto *widget : QApplication::topLevelWidgets())
        if (auto *panel = qobject_cast<QDialog *>(widget); panel && panel->isVisible() &&
            promptText(panel).startsWith(QStringLiteral("Файл изменён другим процессом."))) {
            panel->findChild<QPushButton *>(QStringLiteral("key-f12"))->click();
            return true;
        }
    return false;
}
}
/** Ставит F12 только внешнему уведомлению тестового файла, не stale-панели. */
extern "C" int ue_probe_cancel_external() {
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [] { cancelExternalPanel(); }, Qt::QueuedConnection);
}
/** Отвечает только панели результата; фоновое уведомление сначала отменяется.
 * @param choice 0=Cancel, 1=повторить поиск.
 * @return Приём GUI callback; фактический ответ публикуется отдельно. */
extern "C" int ue_probe_stale_answer(uint64_t choice) {
    staleAnswered.store(false);
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [choice] {
        if (cancelExternalPanel()) return;
        for (auto *widget : QApplication::topLevelWidgets())
            if (auto *panel = qobject_cast<QDialog *>(widget); panel && panel->isVisible() &&
                promptText(panel).startsWith(QStringLiteral("Источник результата изменился"))) {
                const auto name = choice ? QStringLiteral("choice-%1").arg(choice) : QStringLiteral("key-f12");
                panel->findChild<QPushButton *>(name)->click();
                staleAnswered.store(!panel->isVisible());
                return;
            }
    }, Qt::QueuedConnection);
}
/** @return Закрылся ли именно stale-диалог после последнего запроса. */
extern "C" int ue_probe_stale_answered() { return staleAnswered.load(); }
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
                if (dialog && dialog->isVisible() && dialog->objectName() == QStringLiteral("full-search-dialog")) {
                    dialog->findChild<QPlainTextEdit *>(QStringLiteral("search-pattern"))->setPlainText(p);
                    for (auto *box : dialog->findChildren<QCheckBox *>()) {
                        if (box->text().contains(QStringLiteral("регистр"))) box->setChecked(matchCase);
                        if (box->text().contains(QStringLiteral("целиком"))) box->setChecked(word);
                    }
                    auto *replace=dialog->findChild<QPlainTextEdit *>(QStringLiteral("search-replacement"));
                    if(replace)replace->setPlainText(r);
                    dialog->findChild<QPushButton *>(replace?QStringLiteral("search-all"):QStringLiteral("search-next"))->click();
                    dialogAnswered.store(true);
                    return;
                }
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

/** Новый диалог тестируется тем же событием QPushButton, что использует UI. */
extern "C" int ue_probe_search_dialog(const char *pattern, int scope, int all, int regexp, const char *directory) {
    if (!pattern || !directory || !QCoreApplication::instance()) return 0;
    const QString p = QString::fromUtf8(pattern), d = QString::fromUtf8(directory);
    dialogAnswered.store(false);
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [=] {
        for (auto *widget : QApplication::topLevelWidgets()) {
            auto *dialog = qobject_cast<QDialog *>(widget);
            if (!dialog || !dialog->isVisible() || dialog->objectName() != QStringLiteral("full-search-dialog")) continue;
            dialog->findChild<QPlainTextEdit *>(QStringLiteral("search-pattern"))->setPlainText(p);
            auto *areas = dialog->findChild<QComboBox *>(QStringLiteral("search-scope"));
            areas->setCurrentIndex(areas->findData(scope));
            dialog->findChild<QLineEdit *>(QStringLiteral("search-directory"))->setText(d);
            dialog->findChild<QCheckBox *>(QStringLiteral("search-regexp"))->setChecked(regexp);
            dialog->findChild<QPushButton *>(all ? QStringLiteral("search-all") : QStringLiteral("search-next"))->click();
            dialogAnswered.store(true);
            return;
        }
    }, Qt::QueuedConnection);
}
/** Подтверждает настоящее поле replacement в общем literal/regexp диалоге. */
extern "C" int ue_probe_replace_dialog(const char *pattern,const char *replacement,int regexp){
    const auto p=QString::fromUtf8(pattern),r=QString::fromUtf8(replacement);dialogAnswered.store(false);
    return QMetaObject::invokeMethod(QCoreApplication::instance(),[=]{
        for(auto *widget:QApplication::topLevelWidgets()){
            auto *dialog=qobject_cast<QDialog *>(widget);if(!dialog||!dialog->isVisible()||dialog->objectName()!=QStringLiteral("full-search-dialog"))continue;
            auto *replacement=dialog->findChild<QPlainTextEdit *>(QStringLiteral("search-replacement"));if(!replacement)continue;
            dialog->findChild<QPlainTextEdit *>(QStringLiteral("search-pattern"))->setPlainText(p);replacement->setPlainText(r);
            dialog->findChild<QCheckBox *>(QStringLiteral("search-regexp"))->setChecked(regexp);
            dialog->findChild<QPushButton *>(QStringLiteral("search-all"))->click();dialogAnswered.store(true);return;
        }
    },Qt::QueuedConnection);
}

#include "results_model.h"
namespace {
/** Последняя тестовая metadata не содержит текстов или paths. */
std::atomic<uint64_t> resultSets{0}, resultRows{0}, resultLoaded{0};
}
extern "C" int ue_probe_sample_results() {
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [] {
        uint64_t sets=0, rows=0, loaded=0;
        if (auto *shell = mainShell()) for (auto *table : shell->findChildren<QTableView *>()) {
            auto *model = dynamic_cast<uniedit::ResultsModel *>(table->model());
            if (!model) continue;
            ++sets; rows += model->state().rows;
            for (int row=0; row<model->rowCount(); ++row) {
                if (model->data(model->index(row, 2), Qt::DisplayRole).isValid()) ++loaded;
            }
        }
        resultSets.store(sets); resultRows.store(rows); resultLoaded.store(loaded);
    }, Qt::QueuedConnection);
}
extern "C" uint64_t ue_probe_results_count() { return resultSets.load(); }
extern "C" uint64_t ue_probe_results_rows() { return resultRows.load(); }
extern "C" uint64_t ue_probe_results_loaded() { return resultLoaded.load(); }

/** Enter/double-click используют настоящий QTableView, Repeat — его кнопку.
 * @param id Точный ID набора, @param row Глобальный ordinal с нуля.
 * @param match Нулевой номер совпадения строки.
 * @param method 0 Enter, 1 double-click, 2 Repeat, 3 ввод номера результата.
 * @return Ненулевой результат постановки callback на GUI-поток. */
extern "C" int ue_probe_result_action(uint64_t id,uint64_t row,uint64_t match,int method) {
    if(!QCoreApplication::instance())return 0;
    return QMetaObject::invokeMethod(QCoreApplication::instance(),[=]{
        if(auto *shell=mainShell())for(auto *table:shell->findChildren<QTableView *>()){
            auto *model=dynamic_cast<uniedit::ResultsModel *>(table->model());
            if(!model||model->state().id!=id)continue;
            auto *view=table->parentWidget();
            if(auto *tabs=qobject_cast<QTabWidget *>(view->parentWidget()->parentWidget()))tabs->setCurrentWidget(view);
            if(method==4){view->findChild<QPushButton *>(QStringLiteral("results-filter"))->click();return;}
            if(method==5){const auto index=model->index(int(row-model->firstRow()),2);table->setCurrentIndex(index);view->findChild<QPushButton *>(QStringLiteral("results-neighbours"))->click();return;}
            if(method==2){view->findChild<QPushButton *>(QStringLiteral("results-repeat"))->click();return;}
            if(method==3){
                if(auto *tabs=qobject_cast<QTabWidget *>(view->parentWidget()->parentWidget()))tabs->setCurrentWidget(view);
                for(auto *field:view->findChildren<QLineEdit *>())if(field->placeholderText()==QStringLiteral("Номер результата")){
                    field->setText(QString::number(row+1));QTest::keyClick(field,Qt::Key_Return);return;
                }
                return;
            }
            if(row<model->firstRow()||row-model->firstRow()>=uint64_t(model->rowCount()))return;
            // Обнажаем вкладку набора так же, как пользователь перед нажатием Enter.
            if(auto *tabs=qobject_cast<QTabWidget *>(view->parentWidget()->parentWidget()))tabs->setCurrentWidget(view);
            view->findChild<QLineEdit *>(QStringLiteral("results-match"))->setText(QString::number(match+1));
            const auto index=model->index(int(row-model->firstRow()),2);
            table->setCurrentIndex(index);table->scrollTo(index);table->setFocus();
            if(method==1){
                // QTest::mouseDClick посылает только double event; реальная мышь
                // предваряет его первым press/release, задающим pressedIndex.
                QTest::mouseClick(table->viewport(),Qt::LeftButton,Qt::NoModifier,table->visualRect(index).center());
                QTest::mouseDClick(table->viewport(),Qt::LeftButton,Qt::NoModifier,table->visualRect(index).center());
            }
            else QTest::keyClick(table,Qt::Key_Return);
            return;
        }
    },Qt::QueuedConnection);
}
namespace {
/** Асинхронный probe не обращается к QObject с Go потока. */
std::atomic<bool> resultRowReady{false};
}
/** Проверяет готовность окна/первого preview после обычного ввода номера.
 * @param id Точный ID набора, @param row Глобальное начало окна с нуля.
 * @return Принятие callback в очередь; результат читается отдельным atomic getter. */
extern "C" int ue_probe_sample_result_row(uint64_t id,uint64_t row) {
    resultRowReady.store(false);
    return QMetaObject::invokeMethod(QCoreApplication::instance(),[=]{
        if(auto *shell=mainShell())for(auto *table:shell->findChildren<QTableView *>()){
            auto *model=dynamic_cast<uniedit::ResultsModel *>(table->model());
            if(model&&model->state().id==id&&model->firstRow()==row)
                resultRowReady.store(model->data(model->index(0,0)).isValid());
        }
    },Qt::QueuedConnection);
}
/** @return Ненулевое значение, если последняя проба увидела нужный preview. */
extern "C" int ue_probe_result_row_ready(){return resultRowReady.load();}
/** Нажимает настоящее действие экспорта после выделения двух строк native окна. */
extern "C" int ue_probe_export_result(uint64_t id,uint64_t action,uint64_t first,uint64_t last) {
    return QMetaObject::invokeMethod(QCoreApplication::instance(),[=]{
        if(auto *shell=mainShell())for(auto *table:shell->findChildren<QTableView *>()){
            auto *model=dynamic_cast<uniedit::ResultsModel *>(table->model());
            if(!model||model->state().id!=id)continue;
            if(action==UE_RESULTS_CLOSE){
                auto *view=table->parentWidget();
                if(auto *tabs=qobject_cast<QTabWidget *>(view->parentWidget()->parentWidget()))
                    QMetaObject::invokeMethod(tabs,"tabCloseRequested",Qt::DirectConnection,Q_ARG(int,tabs->indexOf(view)));
                return;
            }
            if(action==UE_RESULTS_EXPORT_RANGE||action==UE_RESULTS_COPY_RANGE){
                table->parentWidget()->findChild<QLineEdit *>(QStringLiteral("results-range-first"))->setText(QString::number(first+1));
                table->parentWidget()->findChild<QLineEdit *>(QStringLiteral("results-range-last"))->setText(QString::number(last+1));
            }
            table->clearSelection();
            for(auto row:{first,last}) if(row>=model->firstRow()&&row-model->firstRow()<uint64_t(model->rowCount()))
                table->selectionModel()->select(model->index(int(row-model->firstRow()),0),QItemSelectionModel::Select|QItemSelectionModel::Rows);
            if(auto *button=table->parentWidget()->findChild<QPushButton *>(QStringLiteral("results-export-%1").arg(action)))button->click();
            return;
        }
    },Qt::QueuedConnection);
}
namespace {
std::atomic<uint64_t> lastSampledStyle{0};
}
extern "C" int ue_probe_sample_style(uint64_t handle, uint64_t offset) {
    return QMetaObject::invokeMethod(
        QCoreApplication::instance(),
        [=] {
            if (auto *editor = findView(handle))
                lastSampledStyle.store(editor->send(SCI_GETSTYLEAT, offset));
            else if (auto *shell = mainShell())
                if (auto *widget = shell->findChild<QWidget *>(QStringLiteral("uniedit-browse-%1").arg(handle)))
                    lastSampledStyle.store(static_cast<uniedit::BigFileView *>(widget)->roleAt(offset));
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
            else if (auto *shell = mainShell())
                if (auto *browse = shell->findChild<QWidget *>(QStringLiteral("uniedit-browse-%1").arg(handle)))
                    QTest::keyClick(browse, Qt::Key(key), Qt::KeyboardModifiers(modifiers));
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

#include <QScrollBar>
/** Двигает настоящую глобальную полосу Qt, не вызывает Go action напрямую. */
extern "C" int ue_probe_global_scroll(uint64_t position) {
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [position] {
        if (auto *window = mainShell())
            if (auto *bar = window->findChild<QScrollBar *>(QStringLiteral("global-document-scrollbar")))
                bar->setValue(int(position));
    }, Qt::QueuedConnection);
}

#include "big_file_view.h"
namespace {
/** Численные metadata только показанного Browse, без копии текста/путей. */
std::atomic<uint64_t> browseHandle{0}, browseBytes{0}, browsePosition{0};
}
extern "C" int ue_probe_sample_browse() {
    browseHandle.store(0);
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [] {
        auto *window = mainShell(); if (!window) return;
        auto *tabs = window->findChild<QTabWidget *>(QStringLiteral("document-tabs"));
        if (!tabs || !tabs->currentWidget()) return;
        auto *widget = tabs->currentWidget();
        if (!widget->objectName().startsWith(QStringLiteral("uniedit-browse-"))) return;
        auto *browse = static_cast<uniedit::BigFileView *>(widget);
        browseHandle.store(widget->property("uniedit-view").toULongLong());
        browseBytes.store(browse->textLength());
        if (auto *bar = window->findChild<QScrollBar *>(QStringLiteral("global-document-scrollbar")))
            browsePosition.store(bar->property("raw-position").toULongLong());
    },Qt::QueuedConnection);
}
extern "C" uint64_t ue_probe_browse_handle() {return browseHandle.load();}
extern "C" uint64_t ue_probe_browse_bytes() {return browseBytes.load();}
extern "C" uint64_t ue_probe_browse_position() {return browsePosition.load();}

/** Кликает у конца указанной исходной строки текущего ограниченного Browse. */
extern "C" int ue_probe_browse_click(uint64_t handle,int row,int shift){
    return QMetaObject::invokeMethod(QCoreApplication::instance(),[=]{
        if(auto *shell=mainShell())if(auto *widget=shell->findChild<QWidget *>(QStringLiteral("uniedit-browse-%1").arg(handle))){
            auto *browse=static_cast<uniedit::BigFileView *>(widget);
            const int height=browse->fontMetrics().height();
            QTest::mouseClick(browse->viewport(),Qt::LeftButton,shift?Qt::ShiftModifier:Qt::NoModifier,QPoint(700,row*height+height/2));
        }
    },Qt::QueuedConnection);
}

namespace { std::atomic<bool> commandSubmitted{false}; }
/** Вводит synthetic текст в реальное Command поле и нажимает Enter на Qt thread.
 * @param text UTF-8 command fixture, копируется до возврата вызова.
 * @return Ненулевое значение при постановке в GUI очередь; результат — отдельный token. */
extern "C" int ue_probe_command(const char *text){
    const QString owned=QString::fromUtf8(text);commandSubmitted.store(false);
    return QMetaObject::invokeMethod(QCoreApplication::instance(),[owned]{
        if(auto *shell=mainShell())if(auto *input=shell->findChild<QPlainTextEdit *>(QStringLiteral("command-input"))){
            if(!input->isVisible()||input->isReadOnly())return;
            input->setPlainText(owned);QTest::keyClick(input,Qt::Key_Return);commandSubmitted.store(true);
        }
    },Qt::QueuedConnection);
}
/** Возвращает только успешность тестового Enter, без текста запроса. */
extern "C" int ue_probe_command_submitted(){return commandSubmitted.load();}

namespace { std::atomic<bool> lineMarked{false}; }
/** Меняет настоящее поле по исходному uint64 line ID и при необходимости Enter. */
extern "C" int ue_probe_line_mark(uint64_t line,const char *text,int submit){
 const QString owned=QString::fromUtf8(text);lineMarked.store(false);
 return QMetaObject::invokeMethod(QCoreApplication::instance(),[=]{
  for(auto *widget:QApplication::topLevelWidgets()){
   auto *table=widget->findChild<QTableWidget *>(QStringLiteral("line-command-fields"));
   if(!table||!table->isVisible()||!table->isEnabled())continue;
   for(int row=0;row<table->rowCount();++row){auto *item=table->item(row,0);if(item&&item->data(Qt::UserRole).toULongLong()==line){item->setText(owned);if(submit)QTest::keyClick(table,Qt::Key_Return);lineMarked.store(true);return;}}
  }
 },Qt::QueuedConnection);
}
/** Возвращает только признак ввода поля, не копирует private текст. */
extern "C" int ue_probe_line_marked(){return lineMarked.load();}

namespace {std::atomic<bool> profileAnswered{false};}
/** Выбирает реальный профиль/shortcut и подтверждает стандартный диалог. */
extern "C" int ue_probe_profile(const char *name,const char *key){
 const QString profile=QString::fromUtf8(name),shortcut=QString::fromUtf8(key);profileAnswered.store(false);
 return QMetaObject::invokeMethod(QCoreApplication::instance(),[=]{
  for(auto *w:QApplication::topLevelWidgets())if(w->objectName()=="uniedit-profile-dialog"&&w->isVisible()){
   auto *dialog=qobject_cast<QDialog *>(w);auto *combo=w->findChild<QComboBox *>("profile-name");
   if(!combo||!dialog)return;combo->setCurrentText(profile);
   if(!shortcut.isEmpty())if(auto *edit=w->findChild<QKeySequenceEdit *>("profile-key-5"))edit->setKeySequence(QKeySequence::fromString(shortcut,QKeySequence::PortableText));
   dialog->accept();profileAnswered.store(true);return;
  }
 },Qt::QueuedConnection);
}
/** Признак завершения ввода preferences. */
extern "C" int ue_probe_profile_answered(){return profileAnswered.load();}

namespace {std::atomic<bool> contextChecked{false};}
/** Сверяет лишь синтетический preview контекста через GUI thread. */
extern "C" int ue_probe_context(const char *expected){const auto text=QString::fromUtf8(expected);contextChecked.store(false);return QMetaObject::invokeMethod(QCoreApplication::instance(),[=]{if(auto *shell=mainShell())for(auto *input:shell->findChildren<QPlainTextEdit *>("results-context"))if(input->isVisible()&&input->toPlainText().contains(text)){contextChecked.store(true);return;}},Qt::QueuedConnection);}
/** Последний результат синтетической проверки контекста. */
extern "C" int ue_probe_context_checked(){return contextChecked.load();}

#include "structure_model.h"
#include <QTreeView>
#include <QDockWidget>
namespace {std::atomic<uint64_t> structureRows{0};std::atomic<bool> structureDone{false};}
/** Управляет настоящим QTreeView: select/expand/copy/next/root. */
extern "C" int ue_probe_structure(int row,int mode){
 structureDone.store(false);
 return QMetaObject::invokeMethod(QCoreApplication::instance(),[=]{
  if(auto *shell=mainShell())if(auto *tree=shell->findChild<QTreeView *>("structure-tree")){
   if(!tree->isVisible())return;auto *model=dynamic_cast<uniedit::StructureModel *>(tree->model());if(!model)return;
   auto *dock=shell->findChild<QDockWidget *>("structure-dock");if(!dock)return;
   if(mode==3){dock->findChild<QPushButton *>("structure-next")->click();structureDone.store(true);return;}
   if(mode==4){dock->findChild<QPushButton *>("structure-root")->click();structureDone.store(true);return;}
   const auto parent=model->index(0,0);const auto index=model->index(row,0,parent);if(!index.isValid())return;
   // Сначала обычный selection signal синхронизирует текст; второе действие
   // повторяется после Go ACK отдельным вызовом probe, а не теряет pending event.
   if(mode==0){tree->setCurrentIndex(index);tree->scrollTo(index);structureDone.store(true);return;}
   if(mode==1)dock->findChild<QPushButton *>("structure-expand")->click();
   if(mode==2)dock->findChild<QPushButton *>("structure-copy")->click();
   structureDone.store(true);
  }
 },Qt::QueuedConnection);
}
/** Снимает только число children текущей native страницы. */
extern "C" int ue_probe_structure_sample(){return QMetaObject::invokeMethod(QCoreApplication::instance(),[]{if(auto *shell=mainShell())if(auto *tree=shell->findChild<QTreeView *>("structure-tree"))if(auto *model=dynamic_cast<uniedit::StructureModel *>(tree->model()))structureRows.store(model->page().rows.size());},Qt::QueuedConnection);}
/** Возвращает последний bounded row count. */
extern "C" uint64_t ue_probe_structure_rows(){return structureRows.load();}
/** Подтверждает завершённое действие в widget. */
extern "C" int ue_probe_structure_done(){return structureDone.load();}

#include <QRawFont>
#include <QFontMetrics>
#include <QImage>
namespace {
/** themeSnapshotStatus: 0 — ожидание, 1 — glyph/геометрия/рендер и шрифт 3270 всех виджетов
 * подтверждены, -1 — отказ. */
std::atomic<int> themeSnapshotStatus{0};
}
/** Сохраняет реальный кадр своего окна, не захватывая другие приложения.
 * @param path Необязательный UTF-8 путь PNG synthetic fixture; пусто — только проверка.
 * @return Принята ли GUI очередь; результат доступен отдельным numeric getter. */
extern "C" int ue_probe_theme_snapshot(const char *path) {
    const auto destination = QString::fromUtf8(path);
    themeSnapshotStatus.store(0);
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [destination] {
        auto *shell = mainShell();
        if (!shell) { themeSnapshotStatus.store(-1); return; }
        const auto font = shell->font();
        const auto raw = QRawFont::fromFont(font);
        bool valid = raw.isValid() && raw.familyName() == QStringLiteral("IBM 3270");
        for (uint32_t code = 0x0410; code <= 0x044f; ++code)
            valid = valid && raw.supportsCharacter(code);
        valid = valid && raw.supportsCharacter(0x0401) && raw.supportsCharacter(0x0451);
        const QFontMetrics metrics(font);
        const int width = metrics.horizontalAdvance(QChar('M'));
        for (const auto letter : QStringLiteral("iW09 АЯШёж"))
            valid = valid && metrics.horizontalAdvance(letter) == width;
        // Шрифт окна не доказывает шрифт меню, статуса, подсказок, доков и таблиц: тема
        // платформы windows задаёт им собственные шрифты через хеш шрифтов по классам.
        // Поэтому проверяются ключи этого хеша и шрифт каждого виджета приложения.
        for (const char *name : {"QMenu", "QMenuBar", "QMenuItem", "QMessageBox", "QLabel", "QTipLabel", "QTitleBar",
                                 "QStatusBar", "QMdiSubWindowTitleBar", "QDockWidgetTitle", "QPushButton", "QCheckBox",
                                 "QRadioButton", "QToolButton", "QAbstractItemView", "QListView", "QHeaderView",
                                 "QTreeView", "QListBox", "QComboMenuItem", "QComboLineEdit"})
            valid = valid && QApplication::font(name).family() == font.family();
        for (auto *widget : QApplication::allWidgets()) {
            widget->ensurePolished();
            valid = valid && widget->font().family() == font.family();
        }
        if (valid && !destination.isEmpty())
            valid = shell->grab().save(destination, "PNG");
        themeSnapshotStatus.store(valid ? 1 : -1);
    }, Qt::QueuedConnection);
}
/** @return 0 до GUI результата, 1 при проверенной кириллице/рендере, -1 при отказе. */
extern "C" int ue_probe_theme_snapshot_status() { return themeSnapshotStatus.load(); }

namespace {
std::atomic<uint64_t> selectedLanguage{UINT64_MAX};
}
/** Выбирает язык настоящим пунктом меню в GUI-потоке. */
extern "C" int ue_probe_language(uint64_t id) {
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [=] {
        if (auto *shell = mainShell())
            if (auto *item = shell->findChild<QAction *>(QStringLiteral("language-%1").arg(id)))
                item->trigger();
    }, Qt::QueuedConnection);
}
/** Снимает подтверждённый выбор языка активной вкладки. */
extern "C" int ue_probe_language_selection() {
    selectedLanguage.store(UINT64_MAX);
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [] {
        if (auto *shell = mainShell())
            if (auto *menu = shell->findChild<QMenu *>(QStringLiteral("language-menu")))
                for (auto *item : menu->actions())
                    if (item->isChecked()) selectedLanguage.store(item->data().toULongLong());
    }, Qt::QueuedConnection);
}
extern "C" uint64_t ue_probe_selected_language() { return selectedLanguage.load(); }
