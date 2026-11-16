#include "main_window.h"
#include "ScintillaEditBase.h"
#include <QAction>
#include <QMenu>
#include <QPaintEvent>
#include <QtEndian>
#include <QtTest/QTest>

namespace {
class CountingEditor final : public ScintillaEditBase {
public:
    int paints = 0;
protected:
    void paintEvent(QPaintEvent *event) override {
        ++paints;
        ScintillaEditBase::paintEvent(event);
    }
};
QByteArray state(uint8_t language, uint16_t version = 3) {
    QByteArray data(32, '\0');
    qToLittleEndian<quint16>(version, data.data());
    data[3] = 1; data[4] = 1; data[5] = 2; data[7] = char(language);
    return data;
}
}
class LanguageMenuTest final : public QObject {
    Q_OBJECT
private slots:
    void positionUpdateKeepsTextPaintingIdle() {
        uniedit::MainWindow window([](ue_event) { return UE_OK; });
        auto *editor = new CountingEditor;
        editor->sends(SCI_SETTEXT, 0, "first\nsecond");
        QCOMPARE(window.addView(1, 1, 1, 1, editor), UE_OK);
        auto metadata = state(0);
        metadata[2] = 12;
        qToLittleEndian<quint64>(1, metadata.data() + 8);
        qToLittleEndian<quint64>(1, metadata.data() + 16);
        QCOMPARE(window.applyState(1, 0, metadata), UE_OK);
        window.show();
        QTest::qWait(100);
        editor->paints = 0;
        qToLittleEndian<quint64>(2, metadata.data() + 8);
        QCOMPARE(window.applyState(1, 0, metadata), UE_OK);
        QTest::qWait(50);
        QCOMPARE(editor->paints, 0);
    }
    void selectionFollowsConfirmedTabAndPreservesText() {
        std::vector<ue_event> events;
        uniedit::MainWindow window([&](ue_event event) {
            events.push_back(event);
            if (event.payload_handle) ue_payload_free(event.payload_handle);
            return UE_OK;
        });
        auto *menu = window.findChild<QMenu *>(QStringLiteral("language-menu"));
        QVERIFY(menu); QVERIFY(!menu->isEnabled());
        auto *first = new ScintillaEditBase;
        first->sends(SCI_SETTEXT, 0, "unchanged"); first->send(SCI_SETSAVEPOINT);
        QCOMPARE(window.addView(1, 1, 1, 1, first), UE_OK);
        QCOMPARE(window.applyState(1, uint64_t(1) << UE_ACTION_LANGUAGE, state(6)), UE_OK);
        auto *python = window.findChild<QAction *>(QStringLiteral("language-6"));
        auto *plain = window.findChild<QAction *>(QStringLiteral("language-1"));
        QVERIFY(menu->isEnabled()); QVERIFY(python->isChecked());
        plain->trigger();
        QVERIFY(!events.empty());
        QCOMPARE(events.back().arg0, uint64_t(UE_ACTION_LANGUAGE));
        QCOMPARE(events.back().arg1, uint64_t(1));
        QVERIFY(python->isChecked()); QVERIFY(!plain->isChecked());
        QCOMPARE(window.applyState(1, uint64_t(1) << UE_ACTION_LANGUAGE, state(1)), UE_OK);
        QVERIFY(plain->isChecked()); QVERIFY(!python->isChecked());
        QCOMPARE(first->send(SCI_GETMODIFY), sptr_t(0));
        QCOMPARE(first->send(SCI_GETLENGTH), sptr_t(9));
        QCOMPARE(window.addView(2, 2, 1, 1, new ScintillaEditBase), UE_OK);
        QCOMPARE(window.applyState(2, uint64_t(1) << UE_ACTION_LANGUAGE, state(0)), UE_OK);
        window.activateView(1); QVERIFY(plain->isChecked());
        window.activateView(2); QVERIFY(!plain->isChecked());
        QVERIFY(window.findChild<QAction *>(QStringLiteral("language-0"))->isChecked());
        QCOMPARE(window.applyState(2, uint64_t(1) << UE_ACTION_LANGUAGE, state(255)), UE_INVALID);
        QCOMPARE(window.applyState(2, uint64_t(1) << UE_ACTION_LANGUAGE, state(0, 2)), UE_OK);
    }
};
QTEST_MAIN(LanguageMenuTest)
#include "language_menu_test.moc"
