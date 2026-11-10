#include "browse_navigation.h"
#include "big_file_view.h"
#include <QVariant>
#include <QtTest/QTest>

/** Проверки нормализованного UI без полного файла/индекса в памяти Qt. */
class BrowseNavigationTest final : public QObject {
    Q_OBJECT
  private slots:
    void exactMetadataAndBusyRetry() {
        uint64_t calls = 0, latest = 0;
        uniedit::BrowseNavigation bar(nullptr, [&](uint64_t value) {
            latest = value;
            return ++calls == 1 ? UE_BUSY : UE_OK;
        });
        const uint64_t size = (uint64_t(1) << 54) + 123;
        bar.metrics(7, size, size, bar.Scale, true);
        QCOMPARE(bar.property("raw-size").toULongLong(), size);
        QCOMPARE(bar.property("raw-position").toULongLong(), size);
        QCOMPARE(bar.value(), int(bar.Scale));
        QCOMPARE(calls, uint64_t(0));
        bar.setValue(12345);
        bar.setValue(54321);
        QTRY_COMPARE(calls, uint64_t(2));
        QCOMPARE(latest, uint64_t(54321));
        bar.setValue(7);
        bar.metrics(8, 0, 0, 0, false);
        QTest::qWait(60);
        QCOMPARE(calls, uint64_t(2));
        QVERIFY(!bar.isVisible());
    }
    void mouseOffsetsRemainUTF8AndCarryShift() {
        ue_event latest{};
        uniedit::BigFileView view([&](ue_event event) {latest=event;return UE_OK;});
        view.beginPage();
        const auto first=QStringLiteral("ab🙂\n").toUtf8();
        QCOMPARE(view.appendFragment(1,0,0,first),UE_OK);
        QCOMPARE(view.appendFragment(2,uint64_t(first.size()),0,"cd\n"),UE_OK);
        QCOMPARE(view.finishPage(),UE_OK);
        view.show();QCoreApplication::processEvents();
        const int height=view.fontMetrics().height();
        QTest::mouseClick(view.viewport(),Qt::LeftButton,Qt::NoModifier,QPoint(700,height/2));
        QCOMPARE(latest.arg0,uint64_t(UE_ACTION_SELECT_POSITION));
        QCOMPARE(uint32_t(latest.arg1),uint32_t(6));
        QTest::mouseClick(view.viewport(),Qt::LeftButton,Qt::ShiftModifier,QPoint(700,height+height/2));
        QCOMPARE(uint32_t(latest.arg1),uint32_t(9));
        QVERIFY(latest.arg1 & (uint64_t(1)<<63));
        QCOMPARE(view.textLength(),uint64_t(10));
    }
    void keysKeepModifiersAndReadonlyText() {
        ue_event latest{};
        uniedit::BigFileView view([&](ue_event event) {latest=event;return UE_OK;});
        view.beginPage();
        QCOMPARE(view.appendFragment(100,0,0,"abc\n"),UE_OK);
        QCOMPARE(view.finishPage(),UE_OK);
        QTest::keyClick(&view, Qt::Key_End, Qt::ControlModifier | Qt::ShiftModifier);
        QCOMPARE(latest.arg0,uint64_t(UE_ACTION_NAVIGATE));
        QCOMPARE(latest.arg1,uint64_t(Qt::Key_End) | (uint64_t(1)<<32) | (uint64_t(1)<<33));
        QCOMPARE(view.textLength(),uint64_t(4));
        QTest::keyClick(&view,Qt::Key_Left);
        QCOMPARE(latest.arg1,uint64_t(Qt::Key_Left));
    }
};
QTEST_MAIN(BrowseNavigationTest)
#include "browse_navigation_test.moc"
