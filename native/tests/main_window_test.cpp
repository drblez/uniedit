#include "ScintillaEditBase.h"
#include "bridge.h"
#include "main_window.h"
#include <QAction>
#include <QApplication>
#include <QDesktopServices>
#include <QElapsedTimer>
#include <QLabel>
#include <QMenu>
#include <QMenuBar>
#include <QMessageBox>
#include <QPushButton>
#include <QRegularExpression>
#include <QScopeGuard>
#include <QTabWidget>
#include <QUrl>
#include <QtEndian>
#include <QtTest/QTest>
#include <vector>

namespace {
struct Harness {
    ue_handle app = 0;
    uint64_t serial = 0;
    std::vector<ue_request> views;
    bool poll(ue_event &event) {
        event = {};
        event.size = sizeof(event);
        event.major = 1;
        QElapsedTimer timer;
        timer.start();
        while (timer.elapsed() < 3000) {
            QCoreApplication::processEvents();
            const auto status = ue_poll_event(app, &event);
            if (status == UE_OK)
                return true;
            if (status != UE_EMPTY)
                return false;
            QTest::qWait(1);
        }
        return false;
    }
    bool call(ue_request request, ue_event &event, const QByteArray &bytes = {}) {
        request.size = sizeof(request);
        request.major = 1;
        request.request_id = ++serial;
        if (!bytes.isEmpty() &&
            ue_payload_create(reinterpret_cast<const uint8_t *>(bytes.constData()), bytes.size(),
                              &request.payload_handle) != UE_OK)
            return false;
        const auto status = ue_submit(app, &request);
        if (request.payload_handle)
            ue_payload_free(request.payload_handle);
        return status == UE_OK && poll(event) && event.kind == UE_EVENT_ACK &&
               event.request_id == request.request_id;
    }
    bool create(uint64_t doc, ue_event &event) {
        ue_request request{};
        request.kind = UE_CMD_CREATE_EDITOR;
        request.document_id = doc;
        request.expected_revision = 1;
        request.window_generation = 1;
        request.arg0 = doc;
        request.flags = UE_FULL;
        if (!call(request, event) || event.status != UE_OK)
            return false;
        request.view_handle = event.view_handle;
        request.flags = 0;
        request.arg0 = 0;
        views.push_back(request);
        return true;
    }
    ~Harness() {
        for (auto request : views) {
            request.kind = UE_CMD_DISPOSE_VIEW;
            ue_event event{};
            call(request, event);
        }
        if (app)
            ue_app_dispose(app);
    }
};
uniedit::MainWindow *shell() {
    for (auto *widget : QApplication::topLevelWidgets())
        if (auto *window = dynamic_cast<uniedit::MainWindow *>(widget))
            return window;
    return nullptr;
}
QByteArray state() {
    QByteArray data(32, 0);
    qToLittleEndian<quint16>(1, data.data());
    data[2] = 31;
    data[3] = 1;
    data[4] = 2;
    data[5] = 2;
    qToLittleEndian<quint64>(9007199254740993ULL, data.data() + 8);
    qToLittleEndian<quint64>(7, data.data() + 16);
    data.append(QStringLiteral("Юникод & <test>.txt").toUtf8());
    return data;
}
} // namespace
class MainWindowTest final : public QObject {
    Q_OBJECT
    QUrl openedUpdate_;
    Q_INVOKABLE void captureUpdateUrl(const QUrl &url) { openedUpdate_ = url; }
  private slots:
    /** Принимает только тег, открывая официальный выпуск после выбора пользователя. */
    void updateDialogOpensOfficialRelease() {
        Harness h;
        QCOMPARE(ue_app_create(1, &h.app), UE_OK);
        QCOMPARE(ue_app_show(h.app), UE_OK);
        auto *window = shell();
        QVERIFY(window);
        ue_event event{};
#if defined(Q_OS_WIN) && defined(Q_PROCESSOR_X86_64)
        auto *check = window->findChild<QAction *>(QStringLiteral("action-check-update"));
        QVERIFY(check && check->isEnabled());
        check->trigger();
        QVERIFY(h.poll(event));
        QCOMPARE(event.kind, uint32_t(UE_EVENT_CHECK_UPDATE));
#endif
        ue_request request{};
        request.kind = UE_CMD_UPDATE_RESULT;
        request.arg0 = UE_UPDATE_AVAILABLE;
        QVERIFY(h.call(request, event, "v0.1.0/../../other"));
        QCOMPARE(event.status, uint32_t(UE_INVALID));
        QVERIFY(h.call(request, event, "v0.1.0-preview.7.28"));
        QCOMPARE(event.status, uint32_t(UE_OK));
        auto *dialog = window->findChild<QMessageBox *>(QStringLiteral("uniedit-update-dialog"));
        QVERIFY(dialog);
        auto *open = dialog->findChild<QPushButton *>(QStringLiteral("update-open-release"));
        QVERIFY(open);
        openedUpdate_.clear();
        QDesktopServices::setUrlHandler(QStringLiteral("https"), this, "captureUpdateUrl");
        const auto reset = qScopeGuard([] { QDesktopServices::unsetUrlHandler(QStringLiteral("https")); });
        QVERIFY(openedUpdate_.isEmpty());
        open->click();
        QCOMPARE(openedUpdate_, QUrl(QStringLiteral("https://github.com/drblez/uniedit/releases/tag/v0.1.0-preview.7.28")));
    }
    void closeTabRequestsConfirmationAndKeepsOtherDocument() {
        Harness h;
        QCOMPARE(ue_app_create(1, &h.app), UE_OK);
        QCOMPARE(ue_app_show(h.app), UE_OK);
        ue_event event{};
        QVERIFY(h.create(11, event));
        QVERIFY(h.create(22, event));
        auto *window = shell();
        QVERIFY(window);
        auto *tabs = window->findChild<QTabWidget *>(QStringLiteral("document-tabs"));
        QVERIFY(tabs);
        QCOMPARE(tabs->count(), 2);
        auto *editor = dynamic_cast<ScintillaEditBase *>(tabs->widget(0));
        QVERIFY(editor);
        QCOMPARE(editor->send(SCI_GETUNDOCOLLECTION), sptr_t(0));
        QCOMPARE(editor->send(SCI_GETMARGINTYPEN, 0), sptr_t(SC_MARGIN_NUMBER));
        QVERIFY(editor->send(SCI_GETCARETLINEVISIBLE));
        const auto first = h.views.front();
        QVERIFY(QMetaObject::invokeMethod(tabs, "tabCloseRequested", Qt::DirectConnection,
                                          Q_ARG(int, 0)));
        QVERIFY(h.poll(event));
        QCOMPARE(event.kind, uint32_t(UE_EVENT_ACTION));
        QCOMPARE(event.arg0, uint64_t(UE_ACTION_CLOSE_TAB));
        QCOMPARE(event.document_id, uint64_t(11));
        QCOMPARE(event.view_handle, first.view_handle);
        QCOMPARE(tabs->count(), 2);
        QVERIFY(window->isVisible());
        auto close = first;
        close.kind = UE_CMD_DISPOSE_VIEW;
        QVERIFY(h.call(close, event));
        QCOMPARE(event.status, uint32_t(UE_OK));
        h.views.erase(h.views.begin());
        QCOMPARE(tabs->count(), 1);
        QVERIFY(window->isVisible());
        window->close();
        QVERIFY(h.poll(event));
        QCOMPARE(event.arg0, uint64_t(UE_ACTION_CLOSE));
        QCOMPARE(event.view_handle, uint64_t(0));
        QCOMPARE(tabs->count(), 1);
        QVERIFY(window->isVisible());
    }
    void statusActionsAndMalformedStateRespectDocumentRevision() {
        Harness h;
        QCOMPARE(ue_app_create(1, &h.app), UE_OK);
        QCOMPARE(ue_app_show(h.app), UE_OK);
        ue_event event{};
        QVERIFY(h.create(33, event));
        auto request = h.views.front();
        request.kind = UE_CMD_SET_TAB_STATE;
        request.arg0 = (1ULL << UE_ACTION_SAVE) | (1ULL << UE_ACTION_COPY) |
                       (1ULL << UE_ACTION_CUT) | (1ULL << UE_ACTION_UNDO) |
                       (1ULL << UE_ACTION_CLOSE_TAB);
        QVERIFY(h.call(request, event, state()));
        QCOMPARE(event.status, uint32_t(UE_OK));
        auto *window = shell();
        QVERIFY(window);
        auto *format = window->findChild<QLabel *>(QStringLiteral("document-format"));
        auto *position = window->findChild<QLabel *>(QStringLiteral("document-position"));
        QVERIFY(format && position);
        QVERIFY(format->text().contains(QStringLiteral("UTF-8 BOM")));
        QVERIFY(format->text().contains(QStringLiteral("CRLF")));
        QVERIFY(position->text().contains(QStringLiteral("9007199254740993")));
        QVERIFY(window->windowTitle().contains(QStringLiteral(" *")));
        auto *save = window->findChild<QAction *>(QStringLiteral("action-4"));
        auto *copy = window->findChild<QAction *>(QStringLiteral("action-12"));
        auto *cut = window->findChild<QAction *>(QStringLiteral("action-13"));
        QVERIFY(save && copy && cut);
        QVERIFY(!save->isEnabled());
        QVERIFY(copy->isEnabled());
        QVERIFY(!cut->isEnabled());
        auto stale = request;
        stale.expected_revision++;
        QVERIFY(h.call(stale, event, state()));
        QCOMPARE(event.status, uint32_t(UE_STALE_REVISION));
        const auto before = window->windowTitle();
        for (int scenario = 0; scenario < 10; scenario++) {
            auto bytes = state();
            auto bad = request;
            if (scenario == 0)
                bytes.resize(5);
            if (scenario == 1)
                bytes[3] = 127;
            if (scenario == 2)
                bytes[2] = 63;
            if (scenario == 3)
                bytes[24] = 1;
            if (scenario == 4)
                bytes.append(char(0xff));
            if (scenario == 5)
                bad.arg0 = 1ULL << 63;
            if (scenario == 6)
                bytes[5] = 3;
            if (scenario == 7) {
                bytes[3] = 2;
                bytes[2] = 15;
            }
            if (scenario == 8)
                qToLittleEndian<quint64>(0, bytes.data() + 8);
            if (scenario == 9)
                bytes[2] = 27;
            QVERIFY(h.call(bad, event, bytes));
            QCOMPARE(event.status, uint32_t(UE_INVALID));
            QCOMPARE(window->windowTitle(), before);
        }
        auto editable = state();
        editable[2] = 29;
        QVERIFY(h.call(request, event, editable));
        QCOMPARE(event.status, uint32_t(UE_OK));
        QVERIFY(save->isEnabled());
        save->trigger();
        QVERIFY(h.poll(event));
        QCOMPARE(event.arg0, uint64_t(UE_ACTION_SAVE));
        QCOMPARE(event.document_id, uint64_t(33));
        QCOMPARE(event.revision, uint64_t(1));
        if (event.payload_handle) QCOMPARE(ue_payload_free(event.payload_handle), UE_OK);
        // Fake Go завершает Save и возвращает допуск, прежде чем Open сможет
        // пройти общий барьер действий настоящего Editor.
        auto input = request;
        input.kind = UE_CMD_SET_INPUT;
        input.arg0 = 1;
        input.arg1 = 0;
        QVERIFY(h.call(input, event));
        QCOMPARE(event.status, uint32_t(UE_OK));
        ue_request global{};
        global.kind = UE_CMD_GLOBAL_ACTIONS;
        global.arg0 = (1ULL << UE_ACTION_NEW) | (1ULL << UE_ACTION_OPEN);
        QVERIFY(h.call(global, event));
        QCOMPARE(event.status, uint32_t(UE_OK));
        auto *open = window->findChild<QAction *>(QStringLiteral("action-10"));
        QVERIFY(open && open->isEnabled());
        open->trigger();
        QVERIFY(h.poll(event));
        QCOMPARE(event.arg0, uint64_t(UE_ACTION_OPEN));
        QCOMPARE(event.view_handle, uint64_t(0));
    }
    /** Действие меню при занятой очереди удерживается до кредита, а не теряется;
     * следующее действие до его доставки отклоняется. */
    void busyQueueHoldsMenuActionUntilCredit() {
        Harness h;
        QCOMPARE(ue_app_create(1, &h.app), UE_OK);
        QCOMPARE(ue_app_show(h.app), UE_OK);
        auto *window = shell();
        QVERIFY(window);
        ue_event event{};
        ue_request global{};
        global.kind = UE_CMD_GLOBAL_ACTIONS;
        global.arg0 = 1ULL << UE_ACTION_OPEN;
        QVERIFY(h.call(global, event));
        QCOMPARE(event.status, uint32_t(UE_OK));
        auto *open = window->findChild<QAction *>(QStringLiteral("action-%1").arg(UE_ACTION_OPEN));
        QVERIFY(open && open->isEnabled());
        for (int i = 0; i < UE_QUEUE_CAPACITY + 2; ++i)
            open->trigger();
        for (int i = 0; i < UE_QUEUE_CAPACITY + 1; ++i) {
            QVERIFY(h.poll(event));
            QCOMPARE(event.arg0, uint64_t(UE_ACTION_OPEN));
        }
        QTest::qWait(50);
        event = {};
        event.size = sizeof(event);
        event.major = 1;
        QCOMPARE(ue_poll_event(h.app, &event), UE_EMPTY);
    }
    /** JSON, JSON Lines и XML — подменю «Структура»; каждое действие в меню один раз. */
    void structureMenuGroupsFormatsAndListsEachActionOnce() {
        Harness h;
        QCOMPARE(ue_app_create(1, &h.app), UE_OK);
        QCOMPARE(ue_app_show(h.app), UE_OK);
        auto *window = shell();
        QVERIFY(window);
        // Пункт меню: objectName действия, «-» для разделителя, «Заголовок>» для подменю.
        const auto items = [](const QList<QAction *> &actions) {
            QStringList result;
            for (const auto *item : actions)
                result << (item->isSeparator() ? QStringLiteral("-")
                           : item->menu()      ? item->text() + QStringLiteral(">")
                                               : item->objectName());
            return result;
        };
        const auto id = [](uint64_t action) { return QStringLiteral("action-%1").arg(action); };
        const auto *bar = window->menuBar();
        QCOMPARE(items(bar->actions()), (QStringList{QStringLiteral("Файл>"), QStringLiteral("Правка>"),
                                                     QStringLiteral("Поиск>"), QStringLiteral("Фильтр>"),
                                                     QStringLiteral("Вид>"), QStringLiteral("Структура>"),
                                                     QStringLiteral("Скрипты>"),
                                                     QStringLiteral("Просмотр>"), QStringLiteral("Справка>")}));
        QStringList helpItems{QStringLiteral("action-help"), id(UE_ACTION_SHOW_LOG)};
#if defined(Q_OS_WIN) && defined(Q_PROCESSOR_X86_64)
        helpItems << QStringLiteral("action-check-update");
#endif
        QCOMPARE(items(bar->actions().at(8)->menu()->actions()), helpItems);
        const auto *structure = bar->actions().at(5)->menu();
        QCOMPARE(items(structure->actions()),
                 (QStringList{QStringLiteral("JSON>"), QStringLiteral("JSON Lines>"), QStringLiteral("XML>"),
                              QStringLiteral("-"), id(UE_ACTION_STRUCTURE_CURSOR), id(UE_ACTION_UNFOLD_ALL)}));
        QCOMPARE(items(structure->actions().at(0)->menu()->actions()),
                 (QStringList{id(UE_ACTION_JSON_VALIDATE), id(UE_ACTION_JSON_FORMAT), QStringLiteral("-"),
                              id(UE_ACTION_JSON_KEYS), id(UE_ACTION_JSON_VALUES), QStringLiteral("-"),
                              id(UE_ACTION_FOLD_BLOCK), id(UE_ACTION_JSON_TREE)}));
        QCOMPARE(items(structure->actions().at(1)->menu()->actions()),
                 (QStringList{id(UE_ACTION_JSONL_VALIDATE), id(UE_ACTION_JSONL_FORMAT)}));
        QCOMPARE(items(structure->actions().at(2)->menu()->actions()),
                 (QStringList{id(UE_ACTION_XML_VALIDATE), id(UE_ACTION_XML_FORMAT), QStringLiteral("-"),
                              id(UE_ACTION_XML_TEXT), id(UE_ACTION_XML_ATTRIBUTES), id(UE_ACTION_XPATH),
                              QStringLiteral("-"), id(UE_ACTION_XML_FOLD), id(UE_ACTION_XML_TREE)}));
        // Обход всего дерева меню: каждое действие окна встречается ровно один раз.
        QHash<QString, int> seen;
        std::vector<const QMenu *> pending;
        for (const auto *item : bar->actions())
            pending.push_back(item->menu());
        while (!pending.empty()) {
            const auto *menu = pending.back();
            pending.pop_back();
            for (const auto *item : menu->actions())
                if (item->menu())
                    pending.push_back(item->menu());
                // Справка выполняется без Go и номера действия не имеет.
                else if (!item->isSeparator() && item->objectName() != QStringLiteral("action-help"))
                    ++seen[item->objectName()];
        }
        const auto all = window->findChildren<QAction *>(QRegularExpression(
            QStringLiteral("^(action-\\d+|text-command-\\d+|action-full-screen)$")));
        QVERIFY(!all.isEmpty());
        for (const auto *item : all)
            QVERIFY2(seen.value(item->objectName()) == 1, qUtf8Printable(item->objectName()));
        QCOMPARE(seen.size(), all.size());
    }
};
QTEST_MAIN(MainWindowTest)
#include "main_window_test.moc"
