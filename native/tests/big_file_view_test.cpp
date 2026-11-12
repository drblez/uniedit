#include "big_file_view.h"
#include "bridge.h"
#include <QApplication>
#include <QImage>
#include <QtEndian>
#include <QtTest/QTest>
#include <vector>

class BigFileViewTest final : public QObject {
    Q_OBJECT
  private slots:
    /** Навигация, пришедшая во время перепубликации страницы, не теряется. */
    void navigationRetriesAcrossPageCommit() {
        bool busy = true;
        int accepted = 0;
        uniedit::BigFileView widget([&](ue_event event) {
            if (busy) return UE_BUSY;
            if (event.arg0 == UE_ACTION_NAVIGATE) ++accepted;
            if (event.payload_handle) ue_payload_free(event.payload_handle);
            return UE_OK;
        });
        widget.beginPage();
        QCOMPARE(widget.appendFragment(1, 0, 0, "first\n"), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        widget.show();
        widget.beginPage();
        QTest::keyClick(&widget, Qt::Key_Down);
        QCOMPARE(accepted, 0);
        QCOMPARE(widget.appendFragment(1, 0, 0, "next\n"), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        busy = false;
        QTRY_COMPARE(accepted, 1);
        QTest::qWait(30);
        QCOMPARE(accepted, 1);
    }
    void selectionUsesUTF8BoundariesAndKeepsText() {
        uniedit::BigFileView widget([](ue_event) { return UE_OK; });
        widget.beginPage();
        const auto text = QStringLiteral("я🙂 match\n").toUtf8();
        QCOMPARE(widget.appendFragment(42, 0, 0, text), UE_OK);
        QCOMPARE(widget.setSelection(0, 0), UE_BUSY);
        QCOMPARE(widget.finishPage(), UE_OK);
        QCOMPARE(widget.setSelection(2, 6), UE_OK);
        QCOMPARE(widget.setSelection(3, 6), UE_INVALID);
        QCOMPARE(widget.setSelection(2, 5), UE_INVALID);
        // Anchor/caret могут идти в обратном порядке; ошибки единиц по-прежнему
        // отклоняются независимо от направления выделения.
        QCOMPARE(widget.setSelection(8, 7), UE_OK);
        QCOMPARE(widget.setSelection(8, 3), UE_INVALID);
        QCOMPARE(widget.setSelection(0, uint64_t(text.size()+1)), UE_INVALID);
        widget.resize(900, 240);
        widget.show();
        QCoreApplication::processEvents();
        QImage image(widget.size(), QImage::Format_ARGB32);
        widget.render(&image);
        QCOMPARE(widget.textLength(), uint64_t(text.size()));
        QCOMPARE(widget.originalLine(0), uint64_t(42));
        QCOMPARE(widget.setSelection(6, 6), UE_OK);
        widget.render(&image);
    }
    void abiBindsOriginalNumbersAndRejectsStalePage() {
        ue_handle app = 0, view = 0;
        QCOMPARE(ue_app_create(1, &app), UE_OK);
        uint64_t generation = 1, id = 0;
        auto call = [&](uint32_t kind, uint64_t arg0 = 0, uint64_t arg1 = 0, QByteArray data = {}) {
            ue_request request{};
            request.size = sizeof(request);
            request.major = 1;
            request.kind = kind;
            request.request_id = ++id;
            request.view_handle = view;
            request.document_id = 7;
            request.expected_revision = 1;
            request.window_generation = generation;
            request.arg0 = arg0;
            request.arg1 = arg1;
            if (!data.isNull() &&
                ue_payload_create(reinterpret_cast<const uint8_t *>(data.constData()), data.size(),
                                  &request.payload_handle) != UE_OK)
                qFatal("payload");
            if (ue_submit(app, &request) != UE_OK)
                qFatal("submit");
            if (request.payload_handle)
                ue_payload_free(request.payload_handle);
            QCoreApplication::processEvents();
            ue_event reply{};
            reply.size = sizeof(reply);
            reply.major = 1;
            if (ue_poll_event(app, &reply) != UE_OK)
                qFatal("reply");
            return reply;
        };
        auto reply = call(UE_CMD_CREATE_BROWSE, 11);
        QCOMPARE(reply.status, uint32_t(UE_OK));
        view = reply.view_handle;
        ++generation;
        QCOMPARE(call(UE_CMD_BEGIN_PAGE, 11, 3).status, uint32_t(UE_OK));
        QByteArray payload(27, 0);
        qToLittleEndian<quint64>(998877, payload.data());
        payload.replace(24, 3, "abc");
        QCOMPARE(call(UE_CMD_APPEND_FRAGMENT, 0, 0, payload).status, uint32_t(UE_OK));
        payload.fill('x');
        QCOMPARE(call(UE_CMD_FINISH_PAGE).status, uint32_t(UE_OK));
        uniedit::BigFileView *widget = nullptr;
        for (auto *candidate : QApplication::topLevelWidgets())
            if (candidate->objectName() == QStringLiteral("uniedit-browse-%1").arg(view))
                widget = dynamic_cast<uniedit::BigFileView *>(candidate);
        QVERIFY(widget);
        QCOMPARE(widget->originalLine(0), uint64_t(998877));
        QCOMPARE(widget->textLength(), uint64_t(3));
        ++generation;
        QCOMPARE(call(UE_CMD_BEGIN_PAGE, 11, 4).status, uint32_t(UE_OK));
        QCOMPARE(widget->textLength(), uint64_t(3));
        QByteArray batch;
        for (int i = 0; i < 2; ++i) {
            QByteArray frame(26, 0);
            qToLittleEndian<quint64>(100 + i, frame.data());
            qToLittleEndian<quint64>(2 * i, frame.data() + 8);
            frame.replace(24, 2, i == 0 ? "a\n" : "b\n");
            char size[4];
            qToLittleEndian<quint32>(frame.size(), size);
            batch.append(size, 4);
            batch.append(frame);
        }
        QCOMPARE(call(UE_CMD_APPEND_FRAGMENTS, 0, 0, batch).status, uint32_t(UE_OK));
        QCOMPARE(widget->textLength(), uint64_t(3));
        QCOMPARE(call(UE_CMD_FINISH_PAGE).status, uint32_t(UE_OK));
        QCOMPARE(widget->fragmentCount(), size_t(2));
        QCOMPARE(widget->originalLine(1), uint64_t(101));
        --generation;
        QCOMPARE(call(UE_CMD_SHOW_VIEW).status, uint32_t(UE_STALE_REVISION));
        ++generation;
        QCOMPARE(call(UE_CMD_DISPOSE_VIEW).status, uint32_t(UE_OK));
        QCOMPARE(call(UE_CMD_SHOW_VIEW).status, uint32_t(UE_STALE_HANDLE));
        QCOMPARE(ue_app_dispose(app), UE_OK);
    }
    void longLineIsFragmentedAndPaintsOnlyVisibleFragments() {
        uniedit::BigFileView widget([](ue_event) { return UE_OK; });
        widget.resize(800, 300);
        widget.beginPage();
        const QByteArray fragment(64 * 1024, 'x');
        for (uint64_t index = 0; index < 40; ++index)
            QCOMPARE(widget.appendFragment(123, index * fragment.size(), 3, fragment), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        widget.show();
        QCoreApplication::processEvents();
        QImage image(widget.size(), QImage::Format_ARGB32);
        widget.render(&image);
        QCOMPARE(widget.fragmentCount(), size_t(40));
        QVERIFY(widget.pageBytes() <= 4 * 1024 * 1024);
        QVERIFY(widget.maxPaintBytes() <= 64 * 1024);
        QCOMPARE(widget.originalLine(0), uint64_t(123));
        QCOMPARE(widget.originalLine(39), uint64_t(123));
    }
    void pendingPageNeverClearsVisiblePixels() {
        uniedit::BigFileView widget([](ue_event) { return UE_OK; });
        widget.resize(800, 300);
        widget.beginPage();
        QCOMPARE(widget.appendFragment(1, 0, 0, "old visible page"), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        widget.show();
        QTest::qWait(20);
        const auto before = widget.viewport()->grab().toImage();
        widget.beginPage();
        QCOMPARE(widget.appendFragment(2, 0, 0, "new page"), UE_OK);
        QTest::qWait(80);
        QCOMPARE(widget.textLength(), uint64_t(16));
        QCOMPARE(widget.originalLine(0), uint64_t(1));
        QCOMPARE(widget.viewport()->grab().toImage(), before);
        // Отклонённая порция (offset не с конца draft) не меняет показанный кадр.
        QCOMPARE(widget.appendFragment(2, 7, 0, QByteArray::fromHex("eda080")), UE_INVALID);
        QCOMPARE(widget.viewport()->grab().toImage(), before);
        QCOMPARE(widget.finishPage(), UE_OK);
        QCOMPARE(widget.textLength(), uint64_t(8));
        QCOMPARE(widget.originalLine(0), uint64_t(2));
        QVERIFY(widget.viewport()->grab().toImage() != before);
    }
    void pageAndFragmentBounds() {
        uniedit::BigFileView widget([](ue_event) { return UE_OK; });
        widget.beginPage();
        QCOMPARE(widget.appendFragment(1, 0, 0, QByteArray(65537, 'x')), UE_INVALID);
        QCOMPARE(widget.appendFragment(1, 1, 0, "x"), UE_INVALID);
        const QByteArray fragment(65536, 'x');
        uint64_t offset = 0;
        size_t count = 0;
        while (widget.appendFragment(900, offset, 3, fragment) == UE_OK) {
            offset += fragment.size();
            ++count;
        }
        QVERIFY(count > 30);
        QVERIFY(count < 64);
        QVERIFY(widget.pageBytes() <= 4 * 1024 * 1024);
        QCOMPARE(widget.finishPage(), UE_OK);
        QCOMPARE(widget.appendFragment(901, offset, 0, "x"), UE_BUSY);
        widget.beginPage();
        QCOMPARE(widget.fragmentCount(), count);
        QCOMPARE(widget.appendFragment(0, 0, 4, "скрытые строки"), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        QCOMPARE(widget.originalLine(0), uint64_t(0));
    }
    /** Недопустимые байты принимаются и рисуются блоками; выделение, прокрутка и
     * hit-test используют границы Go, где каждый недопустимый байт — отдельная единица. */
    void invalidBytesUseGoBoundariesAndBlobs() {
        std::vector<ue_event> events;
        uniedit::BigFileView widget([&](ue_event event) {
            events.push_back(event);
            return UE_OK;
        });
        widget.resize(900, 240);
        widget.beginPage();
        // Экранный текст "aNULxEDxA0x80€": NUL — мнемоника, тройка ED A0 80 — три блока.
        const auto text = QByteArray("a\0", 2) + QByteArray::fromHex("eda080e282ac") + "\n";
        QCOMPARE(widget.appendFragment(7, 0, 0, text), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        QCOMPARE(widget.textLength(), uint64_t(9));
        for (uint64_t offset : {0, 1, 2, 3, 4, 5, 8, 9})
            QCOMPARE(widget.setSelection(offset, offset), UE_OK);
        QCOMPARE(widget.setSelection(2, 6), UE_INVALID);
        QCOMPARE(widget.setSelection(3, 7), UE_INVALID);
        QCOMPARE(widget.scroll(6, 0), UE_INVALID);
        QCOMPARE(widget.scroll(4, 0), UE_OK);
        QCOMPARE(widget.setSelection(3, 5), UE_OK);
        widget.show();
        QCoreApplication::processEvents();
        QImage image(widget.size(), QImage::Format_ARGB32);
        widget.render(&image);
        const auto metrics = widget.fontMetrics();
        const auto click = [&](const QString &prefix) {
            events.clear();
            QTest::mouseClick(widget.viewport(), Qt::LeftButton, Qt::NoModifier,
                              QPoint(widget.rulerInset() + metrics.horizontalAdvance(prefix) + 1,
                                     metrics.height() / 2));
            return events.empty() ? ~uint64_t(0) : events.front().arg1 & 0xffffffffu;
        };
        // Щелчок внутри мнемоники выбирает ближайшую границу: после "aNU" — конец NUL.
        QCOMPARE(click(QStringLiteral("aNU")), uint64_t(2));
        QCOMPARE(click(QStringLiteral("aNULxED")), uint64_t(3));
        QCOMPARE(click(QStringLiteral("aNULxEDxA0x80")), uint64_t(5));
    }
};
QTEST_MAIN(BigFileViewTest)
#include "big_file_view_test.moc"
