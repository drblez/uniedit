#include "main_window.h"
#include "column_ruler.h"
#include "scintilla_view.h"
#include "ScintillaEditBase.h"
#include <QApplication>
#include <QTabWidget>
#include <QTabBar>
#include <QtTest/QTest>

/** Проверяет COLS как display-only состояние той же native Document. */
class ColumnRulerTest final:public QObject {
 Q_OBJECT
 private slots:
    /** Шкала переключается, stale binding отклоняется без текста/undo/selection. */
    void overlayKeepsNativeBuffer(){
        uniedit::MainWindow window([](ue_event){return UE_OK;});
        uniedit::NativeController controller({});QCOMPARE(controller.attachShell(&window),UE_OK);
        ue_request r{};ue_event ack{};
        r.kind=UE_CMD_CREATE_EDITOR;r.flags=UE_FULL;r.document_id=17;r.expected_revision=1;r.window_generation=1;r.arg0=31;
        QCOMPARE(controller.execute(r,{},ack),UE_OK);r.view_handle=ack.view_handle;
        r.kind=UE_CMD_BEGIN_PROJECTION;r.window_generation=2;r.arg1=5;
        QCOMPARE(controller.execute(r,{},ack),UE_OK);
        r.kind=UE_CMD_APPEND_PROJECTION;r.arg0=0;r.arg1=0;r.flags=0;
        QCOMPARE(controller.execute(r,"hello",ack),UE_OK);
        r.kind=UE_CMD_FINISH_PROJECTION;QCOMPARE(controller.execute(r,{},ack),UE_OK);
        QCOMPARE(controller.syncShell(r.view_handle),UE_OK);
        auto *editor=window.findChild<ScintillaEditBase *>(QStringLiteral("uniedit-editor-%1").arg(r.view_handle));QVERIFY(editor);
        auto *ruler=window.findChild<QWidget *>(QStringLiteral("column-ruler"));QVERIFY(ruler);
        const auto document=editor->send(SCI_GETDOCPOINTER);
        editor->send(SCI_SETSEL,1,4);
        r.kind=UE_CMD_COLUMNS;r.arg0=1;
        QCOMPARE(window.columns(r),UE_OK);QVERIFY(!ruler->isHidden());
        window.show(); QVERIFY(QTest::qWaitForWindowExposed(&window));
        auto *tabs = window.findChild<QTabWidget *>(QStringLiteral("document-tabs"));
        QCOMPARE(ruler->parentWidget(), tabs);
        const auto rulerTop = ruler->mapTo(&window, QPoint(0, 0));
        const auto editorTop = editor->mapTo(&window, QPoint(0, 0));
        const auto textTop = editor->viewport()->mapTo(&window, QPoint(0, 0));
        QVERIFY(rulerTop.y() >= tabs->tabBar()->mapTo(&window, QPoint(0, tabs->tabBar()->height())).y());
        QVERIFY(rulerTop.y() < editorTop.y());
        QVERIFY(rulerTop.y() + ruler->height() <= textTop.y());
        QCOMPARE(rulerTop.x(), textTop.x());
        QCOMPARE(editor->viewport()->y(), 0);
        const auto firstLine = editor->viewport()->grab().toImage();
        int inset = int(editor->send(SCI_GETMARGINLEFT));
        for (int margin = 0; margin < 5; ++margin) inset += int(editor->send(SCI_GETMARGINWIDTHN, margin));
        bool textVisible = false;
        for (int y = 0; y < editor->send(SCI_TEXTHEIGHT, 0); ++y)
            for (int x = inset; x < inset + 100; ++x) {
                const auto pixel = firstLine.pixelColor(x, y);
                textVisible |= pixel.green() > 100 && pixel.green() > pixel.red() * 2 && pixel.green() > pixel.blue() * 2;
            }
        QVERIFY(textVisible);
        QCOMPARE(editor->send(SCI_GETDOCPOINTER),document);QCOMPARE(editor->send(SCI_GETLENGTH),sptr_t(5));
        QCOMPARE(editor->send(SCI_GETANCHOR),sptr_t(1));QCOMPARE(editor->send(SCI_GETCURRENTPOS),sptr_t(4));
        QCOMPARE(editor->send(SCI_CANUNDO),sptr_t(0));
        r.expected_revision=2;r.arg0=0;QCOMPARE(window.columns(r),UE_STALE_REVISION);QVERIFY(!ruler->isHidden());
        r.expected_revision=1;QCOMPARE(window.columns(r),UE_OK);QVERIFY(ruler->isHidden());
    }
};
QTEST_MAIN(ColumnRulerTest)
#include "column_ruler_test.moc"
