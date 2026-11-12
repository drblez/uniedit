#include "ScintillaEditBase.h"
#include "bridge.h"
#include <QApplication>
#include <QScopeGuard>
#include <QtEndian>
#include <QtTest/QTest>
#include <limits>

class ProjectionTest final : public QObject {
    Q_OBJECT
    ue_handle app_ = 0, view_ = 0;
    uint64_t id_ = 0, revision_ = 1, generation_ = 1;
    ue_event call(uint32_t kind, uint64_t arg0 = 0, uint64_t arg1 = 0, uint32_t flags = 0,
                  QByteArray data = {}) {
        ue_request request{};
        request.size = sizeof(request);
        request.major = 1;
        request.kind = kind;
        request.request_id = ++id_;
        request.view_handle = view_;
        request.document_id = 17;
        request.expected_revision = revision_;
        request.window_generation = generation_;
        request.arg0 = arg0;
        request.arg1 = arg1;
        request.flags = flags;
        if (!data.isNull()) {
            if (ue_payload_create(reinterpret_cast<const uint8_t *>(data.constData()), data.size(),
                                  &request.payload_handle) != UE_OK)
                qFatal("payload");
        }
        const auto submitted = ue_submit(app_, &request);
        if (request.payload_handle)
            ue_payload_free(request.payload_handle);
        if (submitted != UE_OK)
            qFatal("submit %d", int(submitted));
        ue_event event{};
        event.size = sizeof(event);
        event.major = 1;
        for (int attempt = 0; attempt != 1000; ++attempt) {
            QCoreApplication::processEvents();
            const auto status = ue_poll_event(app_, &event);
            if (status == UE_OK)
                return event;
            if (status != UE_EMPTY)
                qFatal("poll %d", int(status));
            QTest::qWait(1);
        }
        qFatal("event timeout");
        return event;
    }
    ScintillaEditBase *editor() {
        const auto name = QStringLiteral("uniedit-editor-%1").arg(view_);
        for (auto *widget : QApplication::topLevelWidgets())
            if (widget->objectName() == name)
                return qobject_cast<ScintillaEditBase *>(widget);
        return nullptr;
    }
    void load(QByteArray text, ue_projection mode) {
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 31, text.size(), mode).status, uint32_t(UE_OK));
        uint64_t offset = 0;
        while (offset < uint64_t(text.size())) {
            const auto chunk = text.mid(qsizetype(offset), UE_MAX_PAYLOAD_BYTES);
            QCOMPARE(call(UE_CMD_APPEND_PROJECTION, offset, 0, 0, chunk).status, uint32_t(UE_OK));
            offset += uint64_t(chunk.size());
        }
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_OK));
    }
  private slots:
    void init() {
        QCOMPARE(ue_app_create(1, &app_), UE_OK);
        revision_ = 1;
        generation_ = 1;
        view_ = 0;
        const auto reply = call(UE_CMD_CREATE_EDITOR, 31, 0, UE_FULL);
        QCOMPARE(reply.status, uint32_t(UE_OK));
        view_ = reply.view_handle;
        QVERIFY(view_);
        QVERIFY(editor());
    }
    void cleanup() {
        // Dispose пользуется binding staged, если тест оставил незавершённую загрузку.
        call(UE_CMD_DISPOSE_VIEW);
        view_ = 0;
        QCOMPARE(ue_app_dispose(app_), UE_OK);
    }
    /** Пустой фильтр — отдельный view; RESET возвращает тот же Scintilla Document. */
    void filterRetainsOriginalNativeBuffer() {
        load("head\nhidden ERROR\nend\n", UE_FULL);
        auto *originalWidget = editor();
        const auto originalDocument = originalWidget->send(SCI_GETDOCPOINTER);
        QCOMPARE(call(UE_CMD_SET_SELECTION, 2, 7).status, uint32_t(UE_OK));
        const auto original = view_, originalGeneration = generation_;
        view_ = 0;
        const auto created = call(UE_CMD_CREATE_EDITOR, 31, original, UE_WINDOWED);
        QCOMPARE(created.status, uint32_t(UE_OK));
        view_ = created.view_handle;
        load({}, UE_WINDOWED);
        QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(0));
        QCOMPARE(call(UE_CMD_FILTER_SWAP, original).status, uint32_t(UE_OK));
        QCOMPARE(originalWidget->send(SCI_GETDOCPOINTER), originalDocument);
        QCOMPARE(originalWidget->send(SCI_GETLENGTH), sptr_t(22));
        QCOMPARE(originalWidget->send(SCI_GETANCHOR), sptr_t(2));
        QCOMPARE(originalWidget->send(SCI_GETCURRENTPOS), sptr_t(7));
        QCOMPARE(call(UE_CMD_FILTER_RESTORE, original + 9999).status, uint32_t(UE_STALE_HANDLE));
        QCOMPARE(call(UE_CMD_FILTER_RESTORE, original).status, uint32_t(UE_OK));
        view_ = original;
        generation_ = originalGeneration;
        QCOMPARE(editor(), originalWidget);
        QCOMPARE(editor()->send(SCI_GETDOCPOINTER), originalDocument);
        QCOMPARE(editor()->send(SCI_GETANCHOR), sptr_t(2));
        QCOMPARE(editor()->send(SCI_GETCURRENTPOS), sptr_t(7));
        QCOMPARE(editor()->send(SCI_CANUNDO), sptr_t(0));
    }
    /** Native поле показывает исходные uint64 IDs; labels не меняют text/undo. */
    void filteredLineLabelsUseOriginalNumbers() {
        load("one\nthree\n",UE_WINDOWED);
        const auto document=editor()->send(SCI_GETDOCPOINTER);
        QByteArray labels(32,0);
        qToLittleEndian<quint64>(0,labels.data());
        qToLittleEndian<quint64>(1,labels.data()+8);
        qToLittleEndian<quint64>(4,labels.data()+16);
        qToLittleEndian<quint64>(4000000000ULL,labels.data()+24);
        QCOMPARE(call(UE_CMD_LINE_LABELS,0,0,0,labels).status,uint32_t(UE_OK));
        char value[32]{};
        editor()->send(SCI_MARGINGETTEXT,1,reinterpret_cast<sptr_t>(value));
        QCOMPARE(QByteArray(value),QByteArray("4000000000"));
        QCOMPARE(editor()->send(SCI_GETDOCPOINTER),document);
        QCOMPARE(editor()->send(SCI_GETLENGTH),sptr_t(10));
        QCOMPARE(editor()->send(SCI_CANUNDO),sptr_t(0));
        labels[16]=0;
        QCOMPARE(call(UE_CMD_LINE_LABELS,0,0,0,labels).status,uint32_t(UE_INVALID));
    }
    void resultSelectionRevealsHiddenLineWithoutChangingDocument() {
        load("head\nhidden ERROR\nend\n",UE_FULL);
        auto *widget = editor(); QVERIFY(widget);
        const auto document = widget->send(SCI_GETDOCPOINTER);
        widget->send(SCI_HIDELINES,1,1);
        QCOMPARE(widget->send(SCI_GETLINEVISIBLE,1),sptr_t(0));
        QCOMPARE(call(UE_CMD_SET_SELECTION,12,17,UE_SELECTION_REVEAL).status,uint32_t(UE_OK));
        QCOMPARE(widget->send(SCI_GETLINEVISIBLE,1),sptr_t(1));
        QCOMPARE(widget->send(SCI_GETANCHOR),sptr_t(12));
        QCOMPARE(widget->send(SCI_GETCURRENTPOS),sptr_t(17));
        QCOMPARE(widget->send(SCI_GETDOCPOINTER),document);
        QCOMPARE(widget->send(SCI_GETLENGTH),sptr_t(22));
        QCOMPARE(widget->send(SCI_CANUNDO),sptr_t(0));
        QCOMPARE(call(UE_CMD_SET_SELECTION,12,17,2).status,uint32_t(UE_INVALID));
    }
    void fullWindowedFullOwnsProjectionOnly() {
        load(QByteArray(3 * 1024 * 1024, 'x'), UE_FULL);
        auto *widget = editor();
        QVERIFY(widget);
        const auto firstDocument = widget->send(SCI_GETDOCPOINTER);
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(3 * 1024 * 1024));
        QCOMPARE(widget->send(SCI_GETCODEPAGE), sptr_t(SC_CP_UTF8));
        QCOMPARE(widget->send(SCI_GETUNDOCOLLECTION), sptr_t(0));
        QCOMPARE(widget->send(SCI_CANUNDO), sptr_t(0));
        load("window", UE_WINDOWED);
        QVERIFY(widget->send(SCI_GETDOCPOINTER) != firstDocument);
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(6));
        QCOMPARE(call(UE_CMD_SET_SELECTION, 2, 5).status, uint32_t(UE_OK));
        QCOMPARE(widget->send(SCI_GETSELECTIONSTART), sptr_t(2));
        QCOMPARE(widget->send(SCI_GETSELECTIONEND), sptr_t(5));
        load("again", UE_FULL);
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(5));
        QCOMPARE(widget->send(SCI_CANUNDO), sptr_t(0));
    }
    void visibleDocumentSurvivesPendingAndRejectedProjection() {
        load("old text\nsecond line\n", UE_WINDOWED);
        auto *widget = editor();
        const auto previous = widget->send(SCI_GETDOCPOINTER);
        QCOMPARE(call(UE_CMD_SET_SELECTION, 2, 5).status, uint32_t(UE_OK));
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 31, 8, UE_WINDOWED).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_APPEND_PROJECTION, 0, 0, 0, "new text").status, uint32_t(UE_OK));
        QTest::qWait(80);
        QCOMPARE(widget->send(SCI_GETDOCPOINTER), previous);
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(21));
        QCOMPARE(widget->send(SCI_GETANCHOR), sptr_t(2));
        QCOMPARE(widget->send(SCI_GETCURRENTPOS), sptr_t(5));
        QByteArray positions(32, 0);
        qToLittleEndian<quint64>(1, positions.data());
        qToLittleEndian<quint64>(4, positions.data() + 8);
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION_STATE, 0, 0, 0, positions).status, uint32_t(UE_OK));
        QVERIFY(widget->send(SCI_GETDOCPOINTER) != previous);
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(8));
        QCOMPARE(widget->send(SCI_GETANCHOR), sptr_t(1));
        QCOMPARE(widget->send(SCI_GETCURRENTPOS), sptr_t(4));
        const auto committed = widget->send(SCI_GETDOCPOINTER);
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 31, 3, UE_WINDOWED).status, uint32_t(UE_OK));
        // Отклоняется порция не с ожидаемого offset; недопустимые байты принимаются.
        QCOMPARE(call(UE_CMD_APPEND_PROJECTION, 1, 0, 0, QByteArray::fromHex("eda080")).status,
                 uint32_t(UE_INVALID));
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_INVALID));
        QCOMPARE(widget->send(SCI_GETDOCPOINTER), committed);
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(8));
    }
    void staleMapAndInvalidSelection() {
        load(QByteArray::fromHex("61d18f62"), UE_WINDOWED);
        --generation_;
        QCOMPARE(call(UE_CMD_SET_SELECTION, 0, 1).status, uint32_t(UE_STALE_REVISION));
        ++generation_;
        QCOMPARE(call(UE_CMD_SET_SELECTION, 2, 3).status, uint32_t(UE_INVALID));
        QCOMPARE(call(UE_CMD_SET_SELECTION, 1, 3).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_SELECTION, 0, 99).status, uint32_t(UE_INVALID));
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 99, 0, UE_FULL).status, uint32_t(UE_STALE_REVISION));
        --generation_;
        QCOMPARE(
            call(UE_CMD_BEGIN_PROJECTION, 31, std::numeric_limits<uint64_t>::max(), UE_FULL).status,
            uint32_t(UE_STALE_REVISION));
    }
    /** Проекция с недопустимыми байтами принимается как есть; Scintilla показывает
     * мнемоники и блоки xHH, а позиции между недопустимыми байтами — границы. */
    void invalidBytesAreProjectedWithRepresentations() {
        ++generation_;
        QCOMPARE(call(UE_CMD_BEGIN_PROJECTION, 31, 4, UE_FULL).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_APPEND_PROJECTION, 0, 0, 0, QByteArray::fromHex("f09f")).status,
                 uint32_t(UE_OK));
        // Финиш требует только полной длины: незавершённый конец — недопустимые байты.
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_INVALID));
        QCOMPARE(call(UE_CMD_APPEND_PROJECTION, 2, 0, 0, QByteArray::fromHex("9880")).status,
                 uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_FINISH_PROJECTION).status, uint32_t(UE_OK));
        QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(4));
        for (const auto &bytes : {QByteArray::fromHex("eda080"), QByteArray::fromHex("f09f"),
                                  QByteArray::fromHex("9880"), QByteArray::fromHex("ff")}) {
            load(bytes, UE_WINDOWED);
            QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(bytes.size()));
        }
        const auto text = QByteArray("a\0\x1b", 3) + QByteArray::fromHex("eda080e2ff") + "z";
        load(text, UE_FULL);
        auto *widget = editor();
        QByteArray stored(text.size() + 1, 0);
        Sci_TextRangeFull range{{0, Sci_Position(text.size())}, stored.data()};
        widget->send(SCI_GETTEXTRANGEFULL, 0, reinterpret_cast<sptr_t>(&range));
        QCOMPARE(stored.left(text.size()), text);
        const auto representation = [widget](const char *character) {
            QByteArray value(16, 0);
            widget->send(SCI_GETREPRESENTATION, reinterpret_cast<uptr_t>(character),
                         reinterpret_cast<sptr_t>(value.data()));
            return QByteArray(value.constData());
        };
        QCOMPARE(representation(""), QByteArray("NUL"));
        QCOMPARE(representation("\x1b"), QByteArray("ESC"));
        QCOMPARE(representation("\xe2"), QByteArray("xE2"));
        QCOMPARE(representation("\xff"), QByteArray("xFF"));
        QCOMPARE(widget->send(SCI_GETREPRESENTATIONAPPEARANCE, reinterpret_cast<uptr_t>("\xe2")),
                 sptr_t(SC_REPRESENTATION_BLOB));
        // Каждый байт тройки ED A0 80 и одиночные E2, FF — отдельные позиции Scintilla.
        for (uint64_t position = 0; position < uint64_t(text.size()); ++position) {
            QCOMPARE(call(UE_CMD_SET_SELECTION, position, position + 1).status, uint32_t(UE_OK));
            QCOMPARE(widget->send(SCI_GETANCHOR), sptr_t(position));
            QCOMPARE(widget->send(SCI_GETCURRENTPOS), sptr_t(position + 1));
        }
        load("root restored", UE_WINDOWED);
        QCOMPARE(editor()->send(SCI_GETLENGTH), sptr_t(13));
    }
    void retainedHandleAndLateQueuedRequest() {
        load("abc", UE_FULL);
        QCOMPARE(call(UE_CMD_RETAIN_VIEW).arg0, uint64_t(2));
        QCOMPARE(call(UE_CMD_DISPOSE_VIEW).status, uint32_t(UE_BUSY));
        QCOMPARE(call(UE_CMD_RELEASE_VIEW).arg0, uint64_t(1));
        const auto disposed = view_;
        QCOMPARE(call(UE_CMD_DISPOSE_VIEW).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SET_SELECTION).status, uint32_t(UE_STALE_HANDLE));
        view_ = 0;
        const auto next = call(UE_CMD_CREATE_EDITOR, 31, 0, UE_WINDOWED);
        QCOMPARE(next.status, uint32_t(UE_OK));
        view_ = next.view_handle;
        QVERIFY(view_ != disposed);
    }
    void globalActionsBypassScintilla() {
        load("window", UE_WINDOWED);
        auto *widget = editor();
        QCOMPARE(call(UE_CMD_SET_SELECTION, 1, 3).status, uint32_t(UE_OK));
        QTest::keyClick(widget, Qt::Key_A, Qt::ControlModifier);
        ue_event event{};
        event.size = sizeof(event);
        event.major = 1;
        QCOMPARE(ue_poll_event(app_, &event), UE_OK);
        QCOMPARE(event.kind, uint32_t(UE_EVENT_ACTION));
        QCOMPARE(event.arg0, uint64_t(UE_ACTION_SELECT_ALL));
        QCOMPARE(event.window_generation, generation_);
        QCOMPARE(widget->send(SCI_GETSELECTIONSTART), sptr_t(1));
        QCOMPARE(widget->send(SCI_GETSELECTIONEND), sptr_t(3));
        // Эмулируем завершение Go action: следующий shortcut ждёт SetInput.
        QCOMPARE(call(UE_CMD_SET_INPUT, 1).status, uint32_t(UE_OK));
        for (auto key : {Qt::Key_Z, Qt::Key_S, Qt::Key_F2}) {
            QTest::keyClick(widget, key, key == Qt::Key_F2 ? Qt::NoModifier : Qt::ControlModifier);
            QCOMPARE(ue_poll_event(app_, &event), UE_OK);
            QCOMPARE(event.kind, uint32_t(UE_EVENT_ACTION));
            QCOMPARE(call(UE_CMD_SET_INPUT, 1).status, uint32_t(UE_OK));
        }
        QCOMPARE(widget->send(SCI_GETLENGTH), sptr_t(6));
    }
};
QTEST_MAIN(ProjectionTest)
#include "projection_test.moc"
