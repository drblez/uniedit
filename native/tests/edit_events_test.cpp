#include "ScintillaEditBase.h"
#include "bridge.h"
#include "scintilla_view.h"
#include <QApplication>
#include <QClipboard>
#include <QDrag>
#include <QDropEvent>
#include <QFile>
#include <QInputMethodEvent>
#include <QMimeData>
#include <QProcess>
#include <QTemporaryDir>
#include <QTimer>
#include <QtEndian>
#include <QtTest/QTest>
#include <deque>

class EditEventsTest final : public QObject {
    Q_OBJECT
    struct OwnedEvent {
        ue_event header;
        QByteArray payload;
    };
    ue_handle app_ = 0, view_ = 0;
    uint64_t requestID_ = 0, generation_ = 1, revision_ = 1;
    std::deque<OwnedEvent> other_;
    bool poll(OwnedEvent &result) {
        ue_event event{};
        event.size = sizeof(event);
        event.major = 1;
        const auto status = ue_poll_event(app_, &event);
        if (status == UE_EMPTY)
            return false;
        if (status != UE_OK)
            qFatal("poll %d", int(status));
        result.header = event;
        result.payload.clear();
        if (event.payload_handle) {
            result.payload.resize(UE_MAX_PAYLOAD_BYTES);
            uint64_t written = 0;
            if (ue_payload_read(event.payload_handle, 0,
                                reinterpret_cast<uint8_t *>(result.payload.data()),
                                result.payload.size(), &written) != UE_OK)
                qFatal("read payload");
            result.payload.resize(qsizetype(written));
            if (ue_payload_free(event.payload_handle) != UE_OK)
                qFatal("free payload");
        }
        return true;
    }
    ue_request request(uint32_t kind, uint64_t arg0 = 0, uint64_t arg1 = 0, uint32_t flags = 0) {
        ue_request result{};
        result.size = sizeof(result);
        result.major = 1;
        result.kind = kind;
        result.request_id = ++requestID_;
        result.view_handle = view_;
        result.document_id = 7;
        result.expected_revision = revision_;
        result.window_generation = generation_;
        result.arg0 = arg0;
        result.arg1 = arg1;
        result.flags = flags;
        return result;
    }
    ue_event call(uint32_t kind, uint64_t arg0 = 0, uint64_t arg1 = 0, uint32_t flags = 0,
                  QByteArray data = {}) {
        auto header = request(kind, arg0, arg1, flags);
        if (!data.isNull() && ue_payload_create(reinterpret_cast<const uint8_t *>(data.constData()),
                                                data.size(), &header.payload_handle) != UE_OK)
            qFatal("create payload");
        for (int attempt = 0;; ++attempt) {
            auto status = ue_submit(app_, &header);
            if (status == UE_OK)
                break;
            if (status != UE_BUSY || attempt > 1000)
                qFatal("submit %d", int(status));
            OwnedEvent event;
            if (poll(event))
                other_.push_back(std::move(event));
            QCoreApplication::processEvents();
            QTest::qWait(1);
        }
        if (header.payload_handle)
            ue_payload_free(header.payload_handle);
        for (int attempt = 0; attempt < 2000; ++attempt) {
            QCoreApplication::processEvents();
            OwnedEvent event;
            if (poll(event)) {
                if (event.header.kind == UE_EVENT_ACK &&
                    event.header.request_id == header.request_id)
                    return event.header;
                other_.push_back(std::move(event));
            } else
                QTest::qWait(1);
        }
        qFatal("ack timeout");
        return {};
    }
    ScintillaEditBase *editor() {
        const auto name = QStringLiteral("uniedit-editor-%1").arg(view_);
        for (auto *widget : QApplication::topLevelWidgets())
            if (widget->objectName() == name)
                return qobject_cast<ScintillaEditBase *>(widget);
        qFatal("editor");
        return nullptr;
    }
    void restore() {
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 11, 4, UE_WINDOWED).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_APPEND_PROJECTION, 0, 0, 0, "abcd").status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_SELECTION, 2, 2).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_INPUT, 1).status, uint32_t(UE_OK));
    }
    std::vector<OwnedEvent> collect() {
        std::vector<OwnedEvent> events;
        // origin отличает предварительную клавишную мутацию от streaming producer.
        uint64_t origin = 0;
        for (int attempt = 0; attempt < 2000; ++attempt) {
            OwnedEvent event;
            if (!other_.empty()) {
                event = std::move(other_.front());
                other_.pop_front();
            } else if (!poll(event)) {
                QTest::qWait(2);
                continue;
            }
            const auto last = event.header.kind == UE_EVENT_EDIT_END;
            if (event.header.kind == UE_EVENT_EDIT_BEGIN)
                origin = event.header.arg1;
            if (event.header.kind == UE_EVENT_EDIT_DATA && origin != 1 && !(origin >> 32)) {
                const auto received = event.header.arg1 + uint64_t(event.payload.size());
                if (call(UE_CMD_EDIT_DATA_DONE, event.header.arg0, received).status != UE_OK)
                    qFatal("Data credit rejected");
            }
            events.push_back(std::move(event));
            if (last)
                return events;
        }
        qFatal("proposal timeout");
        return {};
    }
    void checkBegin(const OwnedEvent &event, uint64_t seq, uint64_t start, uint64_t end,
                    uint64_t origin) {
        QCOMPARE(event.header.kind, uint32_t(UE_EVENT_EDIT_BEGIN));
        QCOMPARE(event.header.arg0, seq);
        QCOMPARE(event.header.arg1 & uint64_t(0xffffffff), origin);
        QCOMPARE(event.header.window_generation, generation_);
        QCOMPARE(event.payload.size(), qsizetype(24));
        QCOMPARE(qFromLittleEndian<quint64>(event.payload.constData()), start);
        QCOMPARE(qFromLittleEndian<quint64>(event.payload.constData() + 8), end);
        QCOMPARE(qFromLittleEndian<quint64>(event.payload.constData() + 16), seq);
    }
  private slots:
    void blockIndentKeys_data() {
        QTest::addColumn<QByteArray>("input"); QTest::addColumn<int>("key");
        QTest::addColumn<QByteArray>("expected");
        QTest::newRow("tab") << QByteArray("a\nb\n") << int(Qt::Key_Tab) << QByteArray("\ta\n\tb\n");
        QTest::newRow("shift-tab") << QByteArray("\ta\n\tb\n") << int(Qt::Key_Backtab) << QByteArray("a\nb\n");
    }
    void blockIndentKeys() {
        QFETCH(QByteArray, input); QFETCH(int, key); QFETCH(QByteArray, expected);
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 11, input.size(), UE_FULL).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_APPEND_PROJECTION, 0, 0, 0, input).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_SELECTION, 0, input.size()).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_INPUT, 1).status, uint32_t(UE_OK));
        QTest::keyClick(editor(), Qt::Key(key));
        const auto events = collect();
        QCOMPARE(events[0].header.arg1, uint64_t(3));
        QCOMPARE(events[1].payload, expected);
        QCOMPARE(events.back().header.status, uint32_t(UE_OK));
    }
    void automaticIndentIsOneProposal() {
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 11, 8, UE_FULL).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_APPEND_PROJECTION, 0, 0, 0, "    call").status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_SELECTION, 8, 8).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_INPUT, 1).status, uint32_t(UE_OK));
        editor()->setProperty("uniedit-auto-indent", true);
        editor()->send(SCI_SETUSETABS, false); editor()->send(SCI_SETEOLMODE, SC_EOL_LF);
        QTest::keyClick(editor(), Qt::Key_Return);
        const auto events = collect();
        QCOMPARE(events.size(), size_t(3));
        QCOMPARE(events[1].payload, QByteArray("\n    "));
        QCOMPARE(events.back().header.status, uint32_t(UE_OK));
    }
    void textCommands_data() {
        QTest::addColumn<QByteArray>("input"); QTest::addColumn<unsigned>("message");
        QTest::addColumn<qint64>("anchor"); QTest::addColumn<qint64>("caret");
        QTest::addColumn<QByteArray>("replacement");
        QTest::newRow("duplicate") << QByteArray("a\nb\nc\n") << unsigned(SCI_SELECTIONDUPLICATE)
            << qint64(0) << qint64(0) << QByteArray("a\na\n");
        QTest::newRow("move-up") << QByteArray("a\nb\nc\n") << unsigned(SCI_MOVESELECTEDLINESUP)
            << qint64(2) << qint64(2) << QByteArray("b\na\n");
        QTest::newRow("move-down") << QByteArray("a\nb\nc\n") << unsigned(SCI_MOVESELECTEDLINESDOWN)
            << qint64(2) << qint64(2) << QByteArray("c\nb\n");
        QTest::newRow("indent") << QByteArray("a\nb\n") << unsigned(SCI_TAB)
            << qint64(0) << qint64(4) << QByteArray("\ta\n\tb\n");
        QTest::newRow("outdent") << QByteArray("\ta\n\tb\n") << unsigned(SCI_BACKTAB)
            << qint64(0) << qint64(6) << QByteArray("a\nb\n");
        QTest::newRow("indent-current-line") << QByteArray("abc\n") << unsigned(SCI_TAB)
            << qint64(2) << qint64(2) << QByteArray("\tabc\n");
        QTest::newRow("outdent-current-line") << QByteArray("\tabc\n") << unsigned(SCI_BACKTAB)
            << qint64(3) << qint64(3) << QByteArray("abc\n");
        QTest::newRow("upper-russian") << QByteArray("ёж\n") << unsigned(SCI_UPPERCASE)
            << qint64(0) << qint64(4) << QByteArray("ЁЖ");
        QTest::newRow("lower-russian") << QByteArray("ЁЖ\n") << unsigned(SCI_LOWERCASE)
            << qint64(0) << qint64(4) << QByteArray("ёж");
        QTest::newRow("streaming") << QByteArray(70000, 'a') << unsigned(SCI_UPPERCASE)
            << qint64(0) << qint64(70000) << QByteArray(70000, 'A');
    }
    void textCommands() {
        QFETCH(QByteArray, input); QFETCH(unsigned, message);
        QFETCH(qint64, anchor); QFETCH(qint64, caret); QFETCH(QByteArray, replacement);
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 11, input.size(), UE_FULL).status, uint32_t(UE_OK));
        for (qsizetype offset = 0; offset < input.size(); offset += UE_MAX_PAYLOAD_BYTES)
            QCOMPARE(call(UE_CMD_APPEND_PROJECTION, offset, 0, 0, input.mid(offset, UE_MAX_PAYLOAD_BYTES)).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_SELECTION, anchor, caret).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_INPUT, 1).status, uint32_t(UE_OK));
        QVERIFY(uniedit::queueEditorTextCommand(editor(), message));
        const auto events = collect();
        QCOMPARE(events.front().header.arg1, uint64_t(3));
        QCOMPARE(events.back().header.kind, uint32_t(UE_EVENT_EDIT_END));
        QCOMPARE(events.back().header.status, uint32_t(UE_OK));
        QByteArray result;
        for (const auto &event : events)
            if (event.header.kind == UE_EVENT_EDIT_DATA) result += event.payload;
        QCOMPARE(result, replacement);
        QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(input.size()));
    }
    void init() {
        other_.clear();
        generation_ = 1;
        revision_ = 1;
        view_ = 0;
        QCOMPARE(ue_app_create(1, &app_), UE_OK);
        const auto created = call(UE_CMD_CREATE_EDITOR, 11, 0, UE_WINDOWED);
        QCOMPARE(created.status, uint32_t(UE_OK));
        view_ = created.view_handle;
        restore();
    }
    void cleanup() {
        QCOMPARE(call(UE_CMD_DISPOSE_VIEW).status, uint32_t(UE_OK));
        QCOMPARE(ue_app_dispose(app_), UE_OK);
        other_.clear();
    }
    void borrowedNativeTextCopiedAndRejectionRestoresRootProjection() {
        QTest::keyClicks(editor(), "X");
        auto events = collect();
        QCOMPARE(events.size(), size_t(3));
        checkBegin(events[0], 1, 2, 2, 1);
        QCOMPARE(events[1].payload, QByteArray("X"));
        QCOMPARE(events[2].header.arg1, uint64_t(1));
        QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(5));
        // Preview показывается до подтверждения X. Отказ X переигрывает
        // ещё не опубликованный Y после восстановления проекции старого root.
        QTest::keyClicks(editor(), "Y");
        QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(6));
        QCOMPARE(call(UE_CMD_RESOLVE_EDIT, 1, 2).status, uint32_t(UE_OK));
        restore();
        events = collect();
        QVERIFY(events.size() >= 2);
        checkBegin(events[0], 2, 2, 2, 1);
        QCOMPARE(events[1].payload, QByteArray("Y"));
    }
    void replacementIsOneProposalAndStylesAreNotEdits() {
        editor()->send(SCI_STARTSTYLING, 0);
        editor()->send(SCI_SETSTYLING, 4, 1);
        OwnedEvent event;
        QVERIFY(!poll(event));
        QCOMPARE(call(UE_CMD_SET_SELECTION, 1, 3).status, uint32_t(UE_OK));
        QTest::keyClicks(editor(), "X");
        const auto events = collect();
        QCOMPARE(events.size(), size_t(3));
        checkBegin(events[0], 1, 1, 3, 1);
        QCOMPARE(events[1].payload, QByteArray("X"));
        QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(3));
        QCOMPARE(editor()->send(SCI_CANUNDO), sptr_t(0));
    }
    /** Диск подтверждает X, пока новый AC уже виден. ACK сверяет снимок X,
     * затем preview публикуется ровно один раз без повторного ввода и swap. */
    void previewKeepsVisibleTypingAheadOfAcknowledgement() {
        auto *widget = editor();
        const auto identity = widget->send(SCI_GETDOCPOINTER);
        QTest::keyClicks(widget, "X");
        collect();
        QTest::keyClicks(widget, "AB");
        QTest::keyClick(widget, Qt::Key_Backspace);
        QTest::keyClicks(widget, "C");
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(7));
        QInputMethodQueryEvent query(Qt::ImEnabled);
        QCoreApplication::sendEvent(widget, &query);
        QVERIFY(query.value(Qt::ImEnabled).toBool());
        ++revision_;
        ++generation_;
        QByteArray length(8, 0);
        qToLittleEndian<quint64>(5, length.data());
        QCOMPARE(call(UE_CMD_ACCEPT_EDIT, 1, 22, 0, length).status, uint32_t(UE_OK));
        // Между ACCEPT и SetInput Go ещё обновляет метаданные; набор не ждёт.
        QTest::keyClicks(widget, "D");
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(8));
        QCOMPARE(call(UE_CMD_SET_INPUT, 1).status, uint32_t(UE_OK));
        const auto events = collect();
        checkBegin(events.front(), 2, 3, 3, 1);
        QCOMPARE(events[1].payload, QByteArray("ACD"));
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(8));
        QCOMPARE(widget->send(SCI_GETDOCPOINTER), identity);
    }
    void confirmedLocalEditAdoptsGoRevisionWithoutReloadingFullBuffer() {
        auto *widget = editor();
        const auto originalDocument = widget->send(SCI_GETDOCPOINTER);
        QTest::keyClicks(widget, "X");
        auto events = collect();
        checkBegin(events.front(), 1, 2, 2, 1);
        ++generation_;
        ++revision_;
        QByteArray length(8, 0);
        qToLittleEndian<quint64>(99, length.data());
        QCOMPARE(call(UE_CMD_ACCEPT_EDIT, 1, 22, 0, length).status, uint32_t(UE_INVALID));
        qToLittleEndian<quint64>(5, length.data());
        QCOMPARE(call(UE_CMD_ACCEPT_EDIT, 1, 22, 0, length).status, uint32_t(UE_OK));
        QCOMPARE(widget->send(SCI_GETDOCPOINTER), originalDocument);
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(5));
        QCOMPARE(call(UE_CMD_ACCEPT_EDIT, 1, 22, 0, length).status, uint32_t(UE_STALE_REVISION));
        QCOMPARE(call(UE_CMD_SET_INPUT, 1).status, uint32_t(UE_OK));
        QTest::keyClicks(widget, "Y");
        events = collect();
        checkBegin(events.front(), 2, 3, 3, 1);
        QCOMPARE(events.front().header.revision, uint64_t(2));
        QCOMPARE(widget->send(SCI_CANUNDO), sptr_t(0));
    }
    void noMutationWithoutPriorQueueCredit() {
        for (int index = 0; index < UE_QUEUE_CAPACITY; ++index) {
            auto header = request(UE_CMD_BARRIER);
            header.view_handle = 0;
            QCOMPARE(ue_submit(app_, &header), UE_OK);
        }
        QTest::keyClicks(editor(), "X");
        QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(4));
        QCoreApplication::processEvents();
        OwnedEvent event;
        for (int index = 0; index < UE_QUEUE_CAPACITY; ++index) {
            QVERIFY(poll(event));
            QCOMPARE(event.header.kind, uint32_t(UE_EVENT_ACK));
        }
        QVERIFY(!poll(event));
        QTest::keyClicks(editor(), "Y");
        const auto events = collect();
        checkBegin(events[0], 1, 2, 2, 1);
    }
    void pasteIsChunkedOwnedAndBackpressured() {
        QString text = QString::fromUtf8("я😀").repeated(140000);
        const auto expected = text.toUtf8();
        QApplication::clipboard()->setText(text);
        QTest::keyClick(editor(), Qt::Key_V, Qt::ControlModifier);
        QApplication::clipboard()->setText("changed after proposal");
        text.clear();
        QTest::qWait(120);
        QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(4));
        const auto events = collect();
        QVERIFY(events.size() > 5);
        checkBegin(events.front(), 1, 2, 2, 3);
        QByteArray actual;
        uint64_t offset = 0;
        for (size_t index = 1; index + 1 < events.size(); ++index) {
            const auto &event = events[index];
            QCOMPARE(event.header.kind, uint32_t(UE_EVENT_EDIT_DATA));
            QCOMPARE(event.header.arg1, offset);
            QVERIFY(event.payload.size() <= UE_MAX_PAYLOAD_BYTES);
            actual += event.payload;
            offset += uint64_t(event.payload.size());
        }
        QCOMPARE(actual, expected);
        QCOMPARE(events.back().header.arg1, uint64_t(expected.size()));
        QCOMPARE(events.back().header.status, uint32_t(UE_OK));
    }
    /** IME commit — одно предложение; одиночный суррогат из clipboard передаётся
     * тройкой WTF-8, а не отклоняет вставку. */
    void imeCommitIsOneProposalAndLoneSurrogateIsWTF8() {
        QInputMethodEvent ime;
        ime.setCommitString(QString::fromUtf8("я😀"));
        QCoreApplication::sendEvent(editor(), &ime);
        auto events = collect();
        checkBegin(events.front(), 1, 2, 2, 2);
        QCOMPARE(events[1].payload, QString::fromUtf8("я😀").toUtf8());
        QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(10));
        QCOMPARE(call(UE_CMD_RESOLVE_EDIT, 1, 2).status, uint32_t(UE_OK));
        restore();
        QApplication::clipboard()->setText(QStringLiteral("a") + QChar(0xd800));
        QTest::keyClick(editor(), Qt::Key_V, Qt::ControlModifier);
        QTest::qWait(30);
        events = collect();
        QCOMPARE(events.back().header.status, uint32_t(UE_OK));
        QCOMPARE(events[1].payload, QByteArray("a\xed\xa0\x80"));
    }
    /** Собственный формат clipboard вставляется исходными байтами проекции. */
    void pasteProjectionBytesFromOwnFormat() {
        const QByteArray projection("a\xff\xed\xa0\x80" "b", 6);
        auto *data = new QMimeData;
        data->setText(QString::fromUtf8(projection));
        data->setData(QStringLiteral("application/x-uniedit-projection"), projection);
        QApplication::clipboard()->setMimeData(data);
        QTest::keyClick(editor(), Qt::Key_V, Qt::ControlModifier);
        QTest::qWait(30);
        const auto events = collect();
        checkBegin(events.front(), 1, 2, 2, 3);
        QCOMPARE(events[1].payload, projection);
        QCOMPARE(events.back().header.status, uint32_t(UE_OK));
        QCOMPARE(events.back().header.arg1, uint64_t(projection.size()));
    }
    void imeQueriesDoNotMaterializeWholeParagraphOrSelection() {
        const auto text = QByteArray("abc\n").repeated(512 * 1024);
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 11, text.size(), UE_FULL).status, uint32_t(UE_OK));
        for (qsizetype offset = 0; offset < text.size(); offset += UE_MAX_PAYLOAD_BYTES)
            QCOMPARE(call(UE_CMD_APPEND_PROJECTION, uint64_t(offset), 0, 0,
                          text.mid(offset, UE_MAX_PAYLOAD_BYTES))
                         .status,
                     uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_SELECTION, 0, text.size()).status, uint32_t(UE_OK));
        QInputMethodQueryEvent query(Qt::ImSurroundingText | Qt::ImCursorPosition |
                                     Qt::ImCurrentSelection | Qt::ImMaximumTextLength);
        QCoreApplication::sendEvent(editor(), &query);
        const auto surrounding = query.value(Qt::ImSurroundingText).toString();
        QVERIFY(!surrounding.isEmpty());
        QVERIFY(surrounding.toUtf8().size() <= 65536);
        QCOMPARE(query.value(Qt::ImCursorPosition).toLongLong(), qlonglong(surrounding.size()));
        QVERIFY(!query.value(Qt::ImCurrentSelection).isValid());
        QVERIFY(!query.value(Qt::ImMaximumTextLength).isValid());
    }
    void imeContextUsesUTF16PositionsAtUTF8WindowEdges() {
        const auto text = QString::fromUtf8("я😀").repeated(20000).toUtf8();
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 11, text.size(), UE_FULL).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_APPEND_PROJECTION, 0, 0, 0, text).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_SELECTION, 59994, 60006).status, uint32_t(UE_OK));
        QInputMethodQueryEvent query(Qt::ImSurroundingText | Qt::ImCursorPosition |
                                     Qt::ImAnchorPosition | Qt::ImCurrentSelection);
        QCoreApplication::sendEvent(editor(), &query);
        const auto surrounding = query.value(Qt::ImSurroundingText).toString();
        QVERIFY(surrounding.toUtf8().size() <= 65536);
        QVERIFY(!surrounding.contains(QChar(0xfffd)));
        const auto cursor = query.value(Qt::ImCursorPosition).toLongLong(),
                   anchor = query.value(Qt::ImAnchorPosition).toLongLong();
        QCOMPARE(cursor - anchor, qlonglong(6));
        QVERIFY(cursor <= surrounding.size());
        QVERIFY(anchor >= 0);
        QCOMPARE(query.value(Qt::ImCurrentSelection).toString(), QString::fromUtf8("я😀я😀"));
    }
    /** Внутренний перенос выделения с недопустимыми байтами вставляет байты проекции;
     * перенос корректного выделения остаётся обычной вставкой. */
    void internalDropOfInvalidBytesUsesProjection() {
        // QDropEvent::source() непуст только внутри QDrag::exec. QSimpleDrag платформы
        // minimal выполняет exec во вложенном цикле событий; offscreen завершает exec
        // сразу, а OLE Windows ждёт физическую кнопку мыши. Поэтому на остальных
        // платформах эта функция выполняется в дочернем процессе на minimal; enable_fonts
        // нужен ue_app_create для загрузки шрифтов приложения.
        if (QGuiApplication::platformName() != QStringLiteral("minimal")) {
            QTemporaryDir directory;
            QVERIFY(directory.isValid());
            const auto report = directory.filePath(QStringLiteral("drop.txt"));
            QProcess child;
            auto environment = QProcessEnvironment::systemEnvironment();
            environment.insert(QStringLiteral("QT_QPA_PLATFORM"), QStringLiteral("minimal:enable_fonts"));
            child.setProcessEnvironment(environment);
            child.start(QCoreApplication::applicationFilePath(),
                        {QStringLiteral("internalDropOfInvalidBytesUsesProjection"), QStringLiteral("-o"),
                         report + QStringLiteral(",txt")});
            QVERIFY(child.waitForFinished(60000));
            QFile output(report);
            QVERIFY(output.open(QIODevice::ReadOnly));
            QVERIFY2(child.exitStatus() == QProcess::NormalExit && child.exitCode() == 0,
                     output.readAll().constData());
            return;
        }
        ++generation_;
        const auto text = QByteArray::fromHex("61ff") + "bcd";
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 11, text.size(), UE_WINDOWED).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_APPEND_PROJECTION, 0, 0, 0, text).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_INPUT, 1).status, uint32_t(UE_OK));
        auto *widget = editor();
        const QPointF target(widget->send(SCI_POINTXFROMPOSITION, 0, 4) + 1,
                             widget->send(SCI_POINTYFROMPOSITION, 0, 4) + 1);
        QCOMPARE(widget->send(SCI_POSITIONFROMPOINTCLOSE, uptr_t(target.x()), sptr_t(target.y())),
                 sptr_t(4));
        // Drop доставляется только виджету, принявшему DragEnter (QApplication::notify).
        // -2 — DragEnter отклонён, -1 — drop не доставлен во время перетаскивания,
        // 0 — drop отклонён, 1 — принят.
        const auto internalDrop = [&] {
            int result = -1;
            QObject scope;
            QTimer::singleShot(0, &scope, [&] {
                QMimeData mime;
                mime.setText(QStringLiteral("x"));
                QDragEnterEvent enter(target.toPoint(), Qt::CopyAction | Qt::MoveAction, &mime,
                                      Qt::LeftButton, Qt::NoModifier);
                QCoreApplication::sendEvent(widget->viewport(), &enter);
                result = -2;
                if (enter.isAccepted()) {
                    QDropEvent drop(target, Qt::CopyAction | Qt::MoveAction, &mime, Qt::LeftButton,
                                    Qt::NoModifier);
                    QCoreApplication::sendEvent(widget->viewport(), &drop);
                    result = drop.isAccepted() ? 1 : 0;
                }
                QDrag::cancel();
            });
            auto *drag = new QDrag(widget);
            auto *data = new QMimeData;
            data->setText(QStringLiteral("x"));
            drag->setMimeData(data);
            drag->exec(Qt::CopyAction | Qt::MoveAction);
            return result;
        };
        QCOMPARE(call(UE_CMD_SET_SELECTION, 0, 2).status, uint32_t(UE_OK));
        QCOMPARE(internalDrop(), 1);
        auto invalid = collect();
        checkBegin(invalid.front(), 1, 4, 4, 3);
        QCOMPARE(invalid[1].payload, QByteArray::fromHex("61ff"));
        QCOMPARE(call(UE_CMD_RESOLVE_EDIT, 1, 2).status, uint32_t(UE_OK));
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 11, text.size(), UE_WINDOWED).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_APPEND_PROJECTION, 0, 0, 0, text).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_INPUT, 1).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_SELECTION, 2, 4).status, uint32_t(UE_OK));
        QCOMPARE(internalDrop(), 1);
        const auto events = collect();
        checkBegin(events.front(), 2, 4, 4, 3);
        QCOMPARE(events[1].payload, QByteArray("x"));
    }
    void resolveStopsProducerBeforeNewProjection() {
        QApplication::clipboard()->setText(QString(2 * 1024 * 1024, QChar('x')));
        QTest::keyClick(editor(), Qt::Key_V, Qt::ControlModifier);
        QCOMPARE(call(UE_CMD_RESOLVE_EDIT, 1, 2).status, uint32_t(UE_OK));
        other_.clear();
        restore();
        QTest::qWait(50);
        OwnedEvent event;
        QVERIFY(!poll(event));
        QTest::keyClicks(editor(), "Y");
        const auto events = collect();
        checkBegin(events.front(), 2, 2, 2, 1);
    }
};
QTEST_MAIN(EditEventsTest)
#include "edit_events_test.moc"
