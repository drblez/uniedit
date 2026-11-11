#include "big_file_view.h"
#include "main_window.h"
#include "terminal_theme.h"
#include "view_layout.h"
#include "ScintillaEditBase.h"
#include <QAction>
#include <QApplication>
#include <QScrollBar>
#include <QTabWidget>
#include <QtTest/QTest>

/** Визуальные настройки не меняют исходные строки и содержимое проекции. */
class WordWrapTest final : public QObject {
    Q_OBJECT
private slots:
    /** Занятая очередь удерживает один шаг и освобождает snapshot каждого отказа. */
    void wrappedNavigationRetriesBusyQueue() {
        bool busy = true;
        int attempts = 0, accepted = 0;
        uniedit::BigFileView widget([&](ue_event event) {
            if (event.arg0 == UE_ACTION_NAVIGATE) {
                ++attempts;
                if (busy) return UE_BUSY;
                ++accepted;
            }
            if (event.payload_handle) ue_payload_free(event.payload_handle);
            return UE_OK;
        });
        widget.beginPage();
        QCOMPARE(widget.appendFragment(1, 0, 0, QByteArray(2000, 'x')), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        QCOMPARE(widget.setWrapEnabled(true), UE_OK);
        widget.show();
        QTest::keyClick(widget.wrappedEditor(), Qt::Key_Down, Qt::ShiftModifier);
        QCOMPARE(attempts, 1);
        QCOMPARE(accepted, 0);
        busy = false;
        QTRY_COMPARE(accepted, 1);
        QTest::qWait(30);
        QCOMPARE(attempts, 2);
    }
    /** Soft wrap сохраняет недопустимые байты/CRLF и точную верхнюю visual строку. */
    void wrappedViewportAndInvalidBytes() {
        uniedit::BigFileView widget([](ue_event event) {
            if (event.payload_handle) ue_payload_free(event.payload_handle);
            return UE_OK;
        });
        const auto bytes = QByteArray(2000, 'x') + QByteArray("\xff\x80\t\r\n", 5);
        widget.resize(260, 120);
        widget.beginPage();
        QCOMPARE(widget.appendFragment(1, 0, 0, bytes), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        QCOMPARE(widget.setWrapEnabled(true), UE_OK);
        widget.show();
        QTest::qWait(30);
        auto *editor = widget.wrappedEditor();
        for (int i = 0; i < bytes.size(); ++i)
            QCOMPARE(uint8_t(editor->send(SCI_GETCHARAT, i)), uint8_t(bytes[i]));
        editor->send(SCI_LINESCROLL, 0, 8);
        const auto top = uniedit::editorViewportOffset(editor);
        QVERIFY(top > 0);
        QVERIFY(top < 2000);
        editor->send(SCI_LINESCROLL, 0, -8);
        uniedit::scrollEditorViewport(editor, top, 0);
        QCOMPARE(uniedit::editorViewportOffset(editor), top);
        QCOMPARE(editor->send(SCI_GETCURRENTPOS), sptr_t(0));
        QCOMPARE(editor->send(SCI_CANUNDO), sptr_t(0));
    }
    /** Все измерения выполняются встроенным шрифтом приложения. */
    void initTestCase() { uniedit::applyTerminalTheme(*qApp); }
    /** Режим доступен пользователю как отдельное checkable действие меню. */
    void wrapActionExists() {
        uniedit::MainWindow window([](ue_event) { return UE_OK; });
        auto *action = window.findChild<QAction *>("action-57");
        QVERIFY(action);
        QVERIFY(action->isCheckable());
        QVERIFY(!action->isEnabled());
    }
    /** Две цифры не требуют резерва под двадцать цифр uint64. */
    void browseNumbersUseNecessaryWidth() {
        uniedit::BigFileView widget([](ue_event) { return UE_OK; });
        widget.resize(640, 200);
        widget.beginPage();
        QCOMPARE(widget.appendFragment(11, 0, 0, "one\n"), UE_OK);
        QCOMPARE(widget.appendFragment(12, 4, 0, "two\n"), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        widget.show();
        QTest::qWait(20);
        const auto width = widget.fontMetrics().horizontalAdvance(QStringLiteral("12"));
        QVERIFY(widget.rulerInset() >= width);
        QVERIFY(widget.rulerInset() <= width + 12);
    }
    /** Поле растёт и снова сужается при переходе между одно- и двузначными номерами. */
    void browseNumberWidthFollowsVisibleRows() {
        uniedit::BigFileView widget([](ue_event) { return UE_OK; });
        widget.resize(640, widget.fontMetrics().height() * 3 + 2);
        widget.beginPage();
        for (uint64_t i = 0; i < 30; ++i)
            QCOMPARE(widget.appendFragment(i + 1, i * 2, 0, "x\n"), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        widget.show();
        QTest::qWait(20);
        const auto small = widget.rulerInset();
        widget.verticalScrollBar()->setValue(20);
        const auto wide = widget.rulerInset();
        QVERIFY(wide > small);
        widget.verticalScrollBar()->setValue(0);
        QCOMPARE(widget.rulerInset(), small);
        widget.setNumberPrefixColumns(6);
        QVERIFY(widget.rulerInset() >= widget.fontMetrics().horizontalAdvance("MMMMMM"));
        widget.setNumberPrefixColumns(0);
        QCOMPARE(widget.rulerInset(), small);
    }
    /** Перенос — состояние вкладки; замена и возврат retained widget его переносят. */
    void independentTabsAndReplacedProjection() {
        uniedit::MainWindow window([](ue_event event) {
            if (event.payload_handle) ue_payload_free(event.payload_handle);
            return UE_OK;
        });
        const auto makeEditor = [] {
            auto *editor = new ScintillaEditBase;
            editor->send(SCI_SETCODEPAGE, SC_CP_UTF8);
            uniedit::applyTerminalEditorStyle(editor);
            editor->sends(SCI_ADDTEXT, 1200, QByteArray(1200, 'x').constData());
            editor->send(SCI_EMPTYUNDOBUFFER);
            editor->send(SCI_SETSEL, 4, 8);
            return editor;
        };
        auto *first = makeEditor(), *second = makeEditor();
        QCOMPARE(window.addView(1, 1, 1, 1, first), UE_OK);
        QCOMPARE(window.addView(2, 2, 1, 1, second), UE_OK);
        window.show();
        ue_request request{};
        request.view_handle = request.document_id = request.expected_revision = request.window_generation = 1;
        request.arg0 = 1;
        QCOMPARE(window.wrapView(request), UE_OK);
        QCOMPARE(first->send(SCI_GETWRAPMODE), sptr_t(SC_WRAP_CHAR));
        QCOMPARE(second->send(SCI_GETWRAPMODE), sptr_t(SC_WRAP_NONE));
        QCOMPARE(first->send(SCI_GETANCHOR), sptr_t(4));
        QCOMPARE(first->send(SCI_GETCURRENTPOS), sptr_t(8));
        QCOMPARE(first->send(SCI_GETLENGTH), sptr_t(1200));
        QCOMPARE(first->send(SCI_CANUNDO), sptr_t(0));
        window.activateView(1);
        auto *action = window.findChild<QAction *>("action-57");
        QVERIFY(action->isChecked());
        window.activateView(2);
        QVERIFY(!action->isChecked());
        auto *replacement = makeEditor();
        QCOMPARE(window.replaceView(1, 3, 1, 1, 2, replacement), UE_OK);
        QCOMPARE(replacement->send(SCI_GETWRAPMODE), sptr_t(SC_WRAP_CHAR));
        request.view_handle = 3; request.window_generation = 2; request.arg0 = 0;
        QCOMPARE(window.wrapView(request), UE_OK);
        QCOMPARE(window.replaceView(3, 1, 1, 1, 3, first), UE_OK);
        QCOMPARE(first->send(SCI_GETWRAPMODE), sptr_t(SC_WRAP_NONE));
    }
    /** Fragment continuation не добавляет LF, resize меняет лишь visual rows. */
    void readonlyWrapPreservesBytesSelectionAndMousePositions() {
        std::vector<ue_event> events;
        uniedit::BigFileView widget([&](ue_event event) {
            events.push_back(event);
            return UE_OK;
        });
        const auto prefix = QStringLiteral("Начало:").toUtf8();
        const auto first = prefix + QString(300, QChar(0x416)).toUtf8();
        const auto last = QStringLiteral("🙂 конец\n").toUtf8();
        widget.resize(180, 160);
        widget.beginPage();
        QCOMPARE(widget.appendFragment(42, 0, 2, first), UE_OK);
        QCOMPARE(widget.appendFragment(42, first.size(), 1, last), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        QCOMPARE(widget.setSelection(prefix.size(), prefix.size() + 10), UE_OK);
        QCOMPARE(widget.setWrapEnabled(true), UE_OK);
        widget.show();
        QTest::qWait(30);
        auto *editor = widget.wrappedEditor();
        QVERIFY(editor);
        QCOMPARE(editor->send(SCI_GETREADONLY), sptr_t(1));
        QCOMPARE(editor->send(SCI_GETLENGTH), sptr_t(first.size() + last.size()));
        QCOMPARE(editor->send(SCI_GETLINECOUNT), sptr_t(2));
        const auto narrow = editor->send(SCI_WRAPCOUNT, 0);
        QVERIFY(narrow > 3);
        QCOMPARE(editor->send(SCI_GETANCHOR), sptr_t(prefix.size()));
        QCOMPARE(editor->send(SCI_GETCURRENTPOS), sptr_t(prefix.size() + 10));
        widget.resize(640, 160);
        QTest::qWait(30);
        QVERIFY(editor->send(SCI_WRAPCOUNT, 0) < narrow);
        QTest::mouseClick(editor->viewport(), Qt::LeftButton, Qt::NoModifier,
                         QPoint(widget.rulerInset() + 10, widget.fontMetrics().height() * 2 + 2));
        QTest::qWait(30);
        QVERIFY(!events.empty());
        QVERIFY(uint32_t(events.back().arg1) > uint32_t(prefix.size()));
        QTest::keyClick(editor, Qt::Key_Down);
        QVERIFY(std::any_of(events.begin(), events.end(), [](const ue_event &event) {
            return event.kind == UE_EVENT_ACTION && event.arg0 == UE_ACTION_NAVIGATE;
        }));
        for (const auto &event : events)
            if (event.payload_handle) QCOMPARE(ue_payload_free(event.payload_handle), UE_OK);
        events.clear();
        QCOMPARE(widget.setSelection(prefix.size() + 10, prefix.size()), UE_OK);
        QCOMPARE(widget.setWrapEnabled(false), UE_OK);
        QCOMPARE(widget.setWrapEnabled(true), UE_OK);
        QCOMPARE(widget.wrappedEditor()->send(SCI_GETANCHOR), sptr_t(prefix.size() + 10));
        QCOMPARE(widget.wrappedEditor()->send(SCI_GETCURRENTPOS), sptr_t(prefix.size()));
    }
    /** Сверхдлинная строка остаётся ограниченной страницей, без полной копии файла. */
    void wrappedPageRemainsBounded() {
        uniedit::BigFileView widget([](ue_event event) {
            if (event.payload_handle) ue_payload_free(event.payload_handle);
            return UE_OK;
        });
        widget.resize(640, 200);
        widget.beginPage();
        const QByteArray part(65536, 'x');
        for (uint64_t i = 0; i < 4; ++i)
            QCOMPARE(widget.appendFragment(1, i * part.size(), 3, part), UE_OK);
        QCOMPARE(widget.finishPage(), UE_OK);
        QCOMPARE(widget.setWrapEnabled(true), UE_OK);
        widget.show();
        QTest::qWait(30);
        QCOMPARE(widget.wrappedEditor()->send(SCI_GETLINECOUNT), sptr_t(1));
        QCOMPARE(widget.wrappedEditor()->send(SCI_GETLENGTH), sptr_t(256 << 10));
        QVERIFY(widget.pageBytes() < 2 << 20);
    }
};
QTEST_MAIN(WordWrapTest)
#include "word_wrap_test.moc"
