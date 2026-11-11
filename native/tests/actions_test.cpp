#include "ScintillaEditBase.h"
#include "actions.h"
#include "bridge.h"
#include "main_window.h"
#include "scintilla_view.h"
#include <QApplication>
#include <QClipboard>
#include <QMimeData>
#include <QScopeGuard>
#include <QTabWidget>
#include <QtEndian>
#include <QtTest/QTest>
#include <vector>

/** Проверяет маршрутизацию clipboard через Go и атомарную публикацию Qt draft. */
class ActionsTest final : public QObject {
    Q_OBJECT
  private slots:
    /** Whole-root job запрещает новый producer; уже начатый edit нельзя
     * молча потерять заморозкой. Freeze не трогает текст/Document/undo/binding. */
    void inputAdmissionRejectsPendingEditAndKeepsDocument() {
        std::vector<ue_event> events;uniedit::NativeEventChannel channel;
        channel.sendEvent=[&](ue_event e){events.push_back(e);return UE_OK;};
        channel.reserve=[](size_t){return UE_OK;};
        channel.release=[](size_t){};
        channel.publishReserved=channel.sendEvent;
        uniedit::NativeController controller(channel);
        auto cleanup=qScopeGuard([&]{for(auto &e:events)if(e.payload_handle)ue_payload_free(e.payload_handle);});
        ue_request r{};ue_event reply{};r.kind=UE_CMD_CREATE_EDITOR;r.flags=UE_FULL;r.document_id=7;r.expected_revision=1;r.window_generation=1;r.arg0=11;
        QCOMPARE(controller.execute(r,{},reply),UE_OK);r.view_handle=reply.view_handle;
        ScintillaEditBase *editor=nullptr;for(auto *w:QApplication::topLevelWidgets())if(w->objectName()==QStringLiteral("uniedit-editor-%1").arg(r.view_handle))editor=qobject_cast<ScintillaEditBase *>(w);QVERIFY(editor);
        r.kind=UE_CMD_BEGIN_PROJECTION;r.window_generation=2;r.arg1=1;QCOMPARE(controller.execute(r,{},reply),UE_OK);
        r.kind=UE_CMD_APPEND_PROJECTION;r.flags=0;r.arg0=0;r.arg1=0;QCOMPARE(controller.execute(r,"a",reply),UE_OK);
        r.kind=UE_CMD_FINISH_PROJECTION_STATE;r.arg0=1;QCOMPARE(controller.execute(r,QByteArray(32,0),reply),UE_OK);
        const auto document=editor->send(SCI_GETDOCPOINTER);
        r.kind=UE_CMD_INPUT_ADMISSION;r.arg0=0;QCOMPARE(controller.execute(r,{},reply),UE_OK);QCOMPARE(reply.arg0,uint64_t(1));
        QTest::keyClick(editor,Qt::Key_X);QVERIFY(events.empty());QCOMPARE(editor->send(SCI_GETLENGTH),sptr_t(1));QCOMPARE(editor->send(SCI_GETDOCPOINTER),document);
        r.arg0=2;QCOMPARE(controller.execute(r,{},reply),UE_INVALID);
        r.arg0=1;QCOMPARE(controller.execute(r,{},reply),UE_OK);QCOMPARE(reply.arg0,uint64_t(0));
        QTest::keyClick(editor,Qt::Key_X);QVERIFY(!events.empty());
        r.arg0=0;QCOMPARE(controller.execute(r,{},reply),UE_BUSY);
    }
    /** Подготовленная замена не создаёт второй видимый tab и закрывает старый handle. */
    void preparedReplacementKeepsOneTabAndInvalidatesOldHandle() {
        uniedit::MainWindow window([](ue_event) { return UE_OK; });
        uniedit::NativeEventChannel channel;
        uniedit::NativeController controller(channel);
        QCOMPARE(controller.attachShell(&window), UE_OK);
        ue_request request{};
        ue_event reply{};
        request.kind = UE_CMD_CREATE_BROWSE;
        request.document_id = 7;
        request.expected_revision = 1;
        request.window_generation = 1;
        request.arg0 = 11;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        const auto oldHandle = reply.view_handle;
        QCOMPARE(controller.syncShell(oldHandle), UE_OK);
        auto *tabs = window.findChild<QTabWidget *>(QStringLiteral("document-tabs"));
        QVERIFY(tabs);
        QCOMPARE(tabs->count(), 1);
        request.kind = UE_CMD_CREATE_EDITOR;
        request.view_handle = 0;
        request.expected_revision = 2;
        request.flags = UE_FULL;
        request.arg0 = 22;
        request.arg1 = oldHandle;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        const auto nextHandle = reply.view_handle;
        QCOMPARE(controller.syncShell(nextHandle), UE_OK);
        QCOMPARE(tabs->count(), 1);
        request.view_handle = nextHandle;
        request.kind = UE_CMD_BEGIN_PROJECTION;
        request.window_generation = 2;
        request.arg1 = 0;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        request.kind = UE_CMD_FINISH_PROJECTION;
        request.flags = 0;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        request.kind = UE_CMD_SWAP_VIEW;
        request.arg0 = oldHandle;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        QCOMPARE(controller.syncShell(nextHandle), UE_OK);
        QCOMPARE(tabs->count(), 1);
        request.kind = UE_CMD_DISPOSE_VIEW;
        request.view_handle = oldHandle;
        request.expected_revision = 1;
        request.window_generation = 1;
        QCOMPARE(controller.execute(request, {}, reply), UE_STALE_HANDLE);
    }
    /** Ctrl+C сообщает глобальное действие и не копирует локальное окно сам. */
    void copyUsesActionWithSelectionInsteadOfLocalClipboard() {
        // events владеет принятыми payload до scope guard; controller владеет editor.
        std::vector<ue_event> events;
        uniedit::NativeEventChannel channel;
        channel.sendEvent = [&](ue_event event) {
            events.push_back(event);
            return UE_OK;
        };
        uniedit::NativeController controller(channel);
        auto cleanup = qScopeGuard([&] {
            for (auto &event : events)
                if (event.payload_handle)
                    ue_payload_free(event.payload_handle);
        });
        ue_request request{};
        request.kind = UE_CMD_CREATE_EDITOR;
        request.flags = UE_FULL;
        request.document_id = 7;
        request.expected_revision = 1;
        request.window_generation = 1;
        request.arg0 = 11;
        ue_event reply{};
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        request.view_handle = reply.view_handle;
        request.kind = UE_CMD_BEGIN_PROJECTION;
        request.window_generation = 2;
        request.arg1 = 6;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        request.kind = UE_CMD_APPEND_PROJECTION;
        request.arg0 = 0;
        QCOMPARE(controller.execute(request,
                                    QByteArray("a\xf0\x9f\x99\x82"
                                               "b"),
                                    reply),
                 UE_OK);
        request.kind = UE_CMD_FINISH_PROJECTION;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        auto *editor = qobject_cast<ScintillaEditBase *>(QApplication::activeWindow());
        for (auto *widget : QApplication::allWidgets())
            if (widget->objectName() ==
                QStringLiteral("uniedit-editor-%1").arg(request.view_handle))
                editor = qobject_cast<ScintillaEditBase *>(widget);
        QVERIFY(editor);
        editor->send(SCI_SETSEL, 1, 5);
        QApplication::clipboard()->setText(QStringLiteral("previous"));
        QTest::keyClick(editor, Qt::Key_C, Qt::ControlModifier);
        QCOMPARE(events.size(), size_t(1));
        QCOMPARE(events[0].arg0, uint64_t(UE_ACTION_COPY));
        QCOMPARE(QApplication::clipboard()->text(), QStringLiteral("previous"));
        uint8_t payload[32]{};
        uint64_t written = 0;
        QCOMPARE(ue_payload_read(events[0].payload_handle, 0, payload, sizeof(payload), &written),
                 UE_OK);
        QCOMPARE(written, uint64_t(32));
        QCOMPARE(qFromLittleEndian<quint64>(payload), uint64_t(1));
        QCOMPARE(qFromLittleEndian<quint64>(payload + 8), uint64_t(5));
    }
    /** Неуспешный или неполный UTF-8 draft сохраняет прежний clipboard. */
    void clipboardDraftIsAllOrNothing() {
        uniedit::NativeEventChannel channel;
        uniedit::NativeController controller(channel);
        ue_request request{};
        ue_event reply{};
        request.document_id = 7;
        request.expected_revision = 1;
        request.window_generation = 1;
        request.kind = UE_CMD_CREATE_EDITOR;
        request.flags = UE_FULL;
        request.arg0 = 11;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        request.view_handle = reply.view_handle;
        request.kind = 25;
        request.flags = 0;
        request.arg0 = 4;
        request.arg1 = 99;
        QApplication::clipboard()->setText(QStringLiteral("previous"));
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        request.kind = 26;
        request.arg0 = 0;
        QCOMPARE(controller.execute(request, QByteArray("\xf0\x9f"), reply), UE_OK);
        request.kind = 27;
        request.arg0 = 2;
        QCOMPARE(controller.execute(request, {}, reply), UE_INVALID);
        QCOMPARE(QApplication::clipboard()->text(), QStringLiteral("previous"));
        request.kind = 25;
        request.arg0 = 4;
        request.arg1 = 100;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        request.kind = 26;
        request.arg0 = 0;
        QCOMPARE(controller.execute(request, QByteArray("\xf0\x9f"), reply), UE_OK);
        request.arg0 = 2;
        QCOMPARE(controller.execute(request, QByteArray("\x99\x82"), reply), UE_OK);
        request.kind = 27;
        request.arg0 = 4;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        QCOMPARE(QApplication::clipboard()->text(), QString::fromUtf8("🙂"));
        QVERIFY(!QApplication::clipboard()->mimeData()->hasFormat(
            QString::fromLatin1(uniedit::kProjectionMime)));
        // Недопустимые байты проекции не отклоняют Commit: текст получает U+FFFD,
        // собственный формат — исходные байты.
        const QByteArray projection("a\xff\xed\xa0\x80" "b", 6);
        request.kind = 25;
        request.arg0 = uint64_t(projection.size());
        request.arg1 = 101;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        request.kind = 26;
        request.arg0 = 0;
        QCOMPARE(controller.execute(request, projection.left(3), reply), UE_OK);
        request.arg0 = 3;
        QCOMPARE(controller.execute(request, projection.mid(3), reply), UE_OK);
        request.kind = 27;
        request.arg0 = uint64_t(projection.size());
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        const auto *data = QApplication::clipboard()->mimeData();
        QCOMPARE(data->data(QString::fromLatin1(uniedit::kProjectionMime)), projection);
        QVERIFY(data->text().startsWith(QStringLiteral("a�")));
        QVERIFY(data->text().endsWith(QStringLiteral("�b")));
    }
};
QTEST_MAIN(ActionsTest)
#include "actions_test.moc"
