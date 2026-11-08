#include "bridge.h"
#include "bridge_internal.h"
#include "ScintillaEditBase.h"
#include <QApplication>
#include <QCoreApplication>
#include <QEventLoop>
#include <QProcess>
#include <QScopeGuard>
#include <QtTest/QTest>
#include <future>
#include <limits>
#include <stdexcept>

class ABITest final : public QObject {
    Q_OBJECT

    static ue_request barrier(uint64_t id) {
        ue_request request{};
        request.size = sizeof(request);
        request.major = UE_ABI_MAJOR;
        request.kind = UE_CMD_BARRIER;
        request.request_id = id;
        return request;
    }
    static ue_event eventHeader() {
        ue_event event{};
        event.size = sizeof(event);
        event.major = UE_ABI_MAJOR;
        return event;
    }

  private slots:
    void fixedWidthsAndVersion() {
        static_assert(sizeof(ue_handle) == 8);
        static_assert(sizeof(ue_request) == 80);
        static_assert(sizeof(ue_event) == 88);
        ue_abi_info info{};
        info.size = sizeof(info);
        QCOMPARE(ue_query_abi(&info), UE_OK);
        QCOMPARE(info.major, uint32_t(1));
        QCOMPARE(info.request_bytes, uint32_t(sizeof(ue_request)));
        QCOMPARE(info.event_bytes, uint32_t(sizeof(ue_event)));
        info.size = 0;
        QCOMPARE(ue_query_abi(&info), UE_INVALID);
        ue_handle handle = 0;
        QCOMPARE(ue_app_create(2, &handle), UE_ABI_MISMATCH);
        QCOMPARE(handle, uint64_t(0));
    }

    void payloadCopiesAndOwnsBytes() {
        uint8_t original[] = {0, 1, 0xff, 4};
        ue_handle payload = 0;
        QCOMPARE(ue_payload_create(original, sizeof(original), &payload), UE_OK);
        original[1] = 88;
        uint8_t out[4]{};
        uint64_t written = 0;
        QCOMPARE(ue_payload_read(payload, 0, out, sizeof(out), &written), UE_OK);
        QCOMPARE(written, uint64_t(4));
        QCOMPARE(out[1], uint8_t(1));
        auto read = std::async(std::launch::async, [&] {
            uint8_t byte = 0;
            uint64_t count = 0;
            return ue_payload_read(payload, 2, &byte, 1, &count) == UE_OK && byte == 0xff && count == 1;
        });
        QVERIFY(read.get());
        QCOMPARE(ue_payload_read(payload, std::numeric_limits<uint64_t>::max(), out, 1, &written),
                 UE_INVALID);
        QCOMPARE(ue_payload_free(payload), UE_OK);
        QCOMPARE(ue_payload_free(payload), UE_STALE_HANDLE);
        QCOMPARE(ue_payload_create(nullptr, uint64_t(UE_MAX_PAYLOAD_BYTES) + 1, &payload), UE_INVALID);
    }

    void queueCopiesHeaderAndRejectsStaleHandles() {
        ue_handle app = 0;
        QCOMPARE(ue_app_create(1, &app), UE_OK);
        const auto cleanup = qScopeGuard([&] {
            QCoreApplication::processEvents();
            ue_app_dispose(app);
        });
        auto request = barrier(17);
        QCOMPARE(ue_submit(app, &request), UE_OK);
        request.request_id = 99;
        ue_event event = eventHeader();
        QCOMPARE(ue_poll_event(app, &event), UE_EMPTY);
        QCOMPARE(ue_app_dispose(app), UE_BUSY);
        ue_status polled = UE_EMPTY;
        QTRY_COMPARE_WITH_TIMEOUT((polled == UE_OK ? polled : (polled = ue_poll_event(app, &event))), UE_OK,
                                  1000);
        QCOMPARE(event.request_id, uint64_t(17));
        QCOMPARE(event.kind, uint32_t(UE_EVENT_ACK));
        QCOMPARE(event.status, uint32_t(UE_OK));
        QCOMPARE(ue_app_dispose(app), UE_OK);
        QCOMPARE(ue_app_dispose(app), UE_STALE_HANDLE);
        QCOMPARE(ue_submit(app, &request), UE_STALE_HANDLE);
    }

    void guiThreadIsRequiredButSubmitAndPollAreQueued() {
        ue_handle app = 0;
        QCOMPARE(ue_app_create(1, &app), UE_OK);
        const auto cleanup = qScopeGuard([&] {
            QCoreApplication::processEvents();
            ue_app_dispose(app);
        });
        auto result = std::async(std::launch::async, [&] { return ue_app_dispose(app); });
        QCOMPARE(result.get(), UE_WRONG_THREAD);
        auto submit = std::async(std::launch::async, [&] {
            auto request = barrier(7);
            return ue_submit(app, &request);
        });
        QCOMPARE(submit.get(), UE_OK);
        ue_event event = eventHeader();
        ue_status polled = UE_EMPTY;
        QTRY_COMPARE_WITH_TIMEOUT((polled == UE_OK ? polled : (polled = ue_poll_event(app, &event))), UE_OK,
                                  1000);
        QCOMPARE(ue_app_dispose(app), UE_OK);
    }

    void boundedCreditsAndMalformedHeaders() {
        ue_handle app = 0;
        QCOMPARE(ue_app_create(1, &app), UE_OK);
        const auto cleanup = qScopeGuard([&] {
            QCoreApplication::processEvents();
            ue_app_dispose(app);
        });
        auto request = barrier(1);
        request.major = 99;
        QCOMPARE(ue_submit(app, &request), UE_ABI_MISMATCH);
        request.major = 1;
        request.size = 1;
        QCOMPARE(ue_submit(app, &request), UE_INVALID);
        for (uint64_t id = 1; id <= UE_QUEUE_CAPACITY; ++id) {
            request = barrier(id);
            QCOMPARE(ue_submit(app, &request), UE_OK);
        }
        request = barrier(9);
        QCOMPARE(ue_submit(app, &request), UE_BUSY);
        QCoreApplication::processEvents(QEventLoop::AllEvents);
        ue_event event = eventHeader();
        for (uint64_t id = 1; id <= UE_QUEUE_CAPACITY; ++id) {
            QCOMPARE(ue_poll_event(app, &event), UE_OK);
            QCOMPARE(event.request_id, id);
        }
        QCOMPARE(ue_poll_event(app, &event), UE_EMPTY);
        QCOMPARE(ue_app_dispose(app), UE_OK);
    }

    void exceptionsDoNotCrossABI() {
        QCOMPARE(uniedit::guarded([]() -> ue_status { throw std::bad_alloc(); }), UE_RESOURCE);
        QCOMPARE(uniedit::guarded([]() -> ue_status { throw std::runtime_error("private source"); }),
                 UE_EXCEPTION);
    }

    void externalQtOwnerCanDisappearBeforeBridge() {
        QProcess child;
        child.start(QCoreApplication::applicationFilePath(), {QStringLiteral("--external-qt-lifetime")});
        QVERIFY(child.waitForFinished(5000));
        QCOMPARE(child.exitStatus(), QProcess::NormalExit);
        QCOMPARE(child.exitCode(), 0);
    }
};

int main(int argc, char **argv) {
    if (argc > 1 && QByteArray(argv[1]) == "--external-qt-lifetime") {
        ue_handle handle = 0;
        {
            QApplication application(argc, argv);
            if (ue_app_create(1, &handle) != UE_OK)
                return 2;
            ue_handle view = 0;
            uint64_t id = 0;
            const auto call = [&](uint32_t kind, uint64_t arg0, uint64_t arg1) {
                ue_request request{};
                request.size = sizeof(request);
                request.major = 1;
                request.kind = kind;
                request.request_id = ++id;
                request.view_handle = view;
                request.document_id = 7;
                request.expected_revision = 1;
                request.window_generation = kind == UE_CMD_CREATE_EDITOR ? 1 : 2;
                request.flags = kind == UE_CMD_CREATE_EDITOR || kind == UE_CMD_BEGIN_PROJECTION ? UE_FULL : 0;
                request.arg0 = arg0;
                request.arg1 = arg1;
                if (ue_submit(handle, &request) != UE_OK)
                    return false;
                QCoreApplication::processEvents();
                ue_event ack{};
                ack.size = sizeof(ack);
                ack.major = 1;
                if (ue_poll_event(handle, &ack) != UE_OK || ack.status != UE_OK)
                    return false;
                if (kind == UE_CMD_CREATE_EDITOR)
                    view = ack.view_handle;
                return true;
            };
            if (!call(UE_CMD_CREATE_EDITOR, 11, 0) || !call(UE_CMD_BEGIN_PROJECTION, 11, 0) ||
                !call(UE_CMD_FINISH_PROJECTION, 0, 0) || !call(UE_CMD_SET_INPUT, 1, 0))
                return 3;
            ScintillaEditBase *editor = nullptr;
            for (auto *widget : QApplication::topLevelWidgets())
                if (widget->objectName() == QStringLiteral("uniedit-editor-%1").arg(view))
                    editor = qobject_cast<ScintillaEditBase *>(widget);
            if (!editor)
                return 7;
            QTest::keyClicks(editor, "X");
            if (editor->send(SCI_GETLENGTH) != 1)
                return 10;
            // Begin/Data остаются непрочитанными при уничтожении внешнего QApplication.
        }
        ue_event event{};
        event.size = sizeof(event);
        event.major = 1;
        if (ue_poll_event(handle, &event) != UE_STALE_HANDLE)
            return 4;
        ue_handle next = 0;
        if (ue_app_create(1, &next) != UE_OK || next == handle)
            return 5;
        ue_handle payloadHandles[16]{};
        for (auto &slot : payloadHandles)
            if (ue_payload_create(nullptr, 0, &slot) != UE_OK)
                return 8;
        for (auto slot : payloadHandles)
            if (ue_payload_free(slot) != UE_OK)
                return 9;
        return ue_app_dispose(next) == UE_OK ? 0 : 6;
    }
    QApplication application(argc, argv);
    ABITest test;
    return QTest::qExec(&test, argc, argv);
}
#include "abi_test.moc"
