#include "ScintillaEditBase.h"
#include "bridge.h"
#include <QApplication>
#include <QElapsedTimer>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QtEndian>
#include <QtTest/QTest>
#include <algorithm>
#include <vector>

class EditLatencyTest final : public QObject {
    Q_OBJECT
    ue_handle app_ = 0, view_ = 0;
    uint64_t id_ = 0, revision_ = 1, generation_ = 1, root_ = 1;
    ue_event call(uint32_t kind, uint64_t a = 0, uint64_t b = 0, uint32_t flags = 0,
                  const QByteArray &text = {}) {
        ue_request request{};
        request.size = sizeof(request);
        request.major = 1;
        request.kind = kind;
        request.request_id = ++id_;
        request.view_handle = view_;
        request.document_id = 7;
        request.expected_revision = revision_;
        request.window_generation = generation_;
        request.arg0 = a;
        request.arg1 = b;
        request.flags = flags;
        if (!text.isNull() && ue_payload_create(reinterpret_cast<const uint8_t *>(text.constData()),
                                                text.size(), &request.payload_handle) != UE_OK)
            qFatal("payload");
        if (ue_submit(app_, &request) != UE_OK)
            qFatal("submit");
        if (request.payload_handle)
            ue_payload_free(request.payload_handle);
        QCoreApplication::processEvents();
        ue_event reply{};
        reply.size = sizeof(reply);
        reply.major = 1;
        if (ue_poll_event(app_, &reply) != UE_OK || reply.kind != UE_EVENT_ACK || reply.status != UE_OK ||
            reply.request_id != request.request_id)
            qFatal("ack");
        return reply;
    }
    ScintillaEditBase *editor() {
        for (auto *widget : QApplication::topLevelWidgets())
            if (widget->objectName() == QStringLiteral("uniedit-editor-%1").arg(view_))
                return qobject_cast<ScintillaEditBase *>(widget);
        return nullptr;
    }
    void load(const QByteArray &text, uint32_t mode) {
        ++generation_;
        call(UE_CMD_BEGIN_PROJECTION, root_, uint64_t(text.size()), mode);
        call(UE_CMD_APPEND_PROJECTION, 0, 0, 0, text);
        call(UE_CMD_FINISH_PROJECTION);
    }
  private slots:
    void nativePartOfEditAndModeSwitch() {
        QCOMPARE(ue_app_create(1, &app_), UE_OK);
        view_ = call(UE_CMD_CREATE_EDITOR, root_, 0, UE_FULL).view_handle;
        const auto original = QByteArray("base\n").repeated(1024);
        load(original, UE_FULL);
        call(UE_CMD_SHOW_VIEW);
        auto *widget = editor();
        QVERIFY(widget);
        QCoreApplication::processEvents();
        const auto firstDocument = widget->send(SCI_GETDOCPOINTER);
        std::vector<double> samples;
        for (uint64_t sequence = 1; sequence <= 100; ++sequence) {
            call(UE_CMD_SET_SELECTION, 0, 0);
            call(UE_CMD_SET_INPUT, 1);
            QElapsedTimer timer;
            timer.start();
            QTest::keyClicks(widget, "x");
            for (uint32_t kind : {UE_EVENT_EDIT_BEGIN, UE_EVENT_EDIT_DATA, UE_EVENT_EDIT_END}) {
                ue_event event{};
                event.size = sizeof(event);
                event.major = 1;
                QCOMPARE(ue_poll_event(app_, &event), UE_OK);
                QCOMPARE(event.kind, kind);
                QCOMPARE(event.arg0, sequence);
                QCOMPARE(event.status, uint32_t(UE_OK));
                if (event.payload_handle)
                    QCOMPARE(ue_payload_free(event.payload_handle), UE_OK);
            }
            // Native-only acknowledgement contract. Real Go Commit/undo is measured
            // in integration/qt over the 64-MiB disk root, not simulated here.
            ++revision_;
            ++generation_;
            ++root_;
            QByteArray length(8, 0);
            qToLittleEndian<quint64>(uint64_t(original.size()) + sequence, length.data());
            call(UE_CMD_ACCEPT_EDIT, sequence, root_, 0, length);
            widget->viewport()->repaint();
            samples.push_back(double(timer.nsecsElapsed()) / 1e6);
            QCOMPARE(widget->send(SCI_GETDOCPOINTER), firstDocument);
            QCOMPARE(widget->send(SCI_CANUNDO), sptr_t(0));
        }
        const auto current = QByteArray(100, 'x') + original;
        load(current.mid(100, 128), UE_WINDOWED);
        call(UE_CMD_SET_SELECTION, 1, 3);
        QCOMPARE(widget->send(SCI_GETSELECTIONSTART), sptr_t(1));
        QCOMPARE(widget->send(SCI_GETSELECTIONEND), sptr_t(3));
        load(current, UE_FULL);
        call(UE_CMD_SET_SELECTION, 1, 3);
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(current.size()));
        QCOMPARE(widget->send(SCI_CANUNDO), sptr_t(0));
        auto ordered = samples;
        std::sort(ordered.begin(), ordered.end());
        QJsonArray times;
        for (const auto value : samples)
            times.append(value);
        QJsonObject report{{"scope", "native-only"}, {"samples_ms", times},
                           {"p95_ms", ordered[94]},  {"max_ms", ordered[99]},
                           {"headless", true},       {"native_input_validated", false}};
        qInfo().noquote() << "UNIEDIT_NATIVE_METRICS=" + QJsonDocument(report).toJson(QJsonDocument::Compact);
        QVERIFY(ordered[94] <= 100);
        QVERIFY(ordered[99] <= 1000);
        call(UE_CMD_DISPOSE_VIEW);
        QCOMPARE(ue_app_dispose(app_), UE_OK);
    }
};
QTEST_MAIN(EditLatencyTest)
#include "edit_latency_test.moc"
