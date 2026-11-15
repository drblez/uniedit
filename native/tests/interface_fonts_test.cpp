#include "main_window.h"
#include "profile_settings.h"
#include "terminal_theme.h"
#include "ScintillaEditBase.h"
#include <QApplication>
#include <QCheckBox>
#include <QDialog>
#include <QDockWidget>
#include <QFontComboBox>
#include <QFontDatabase>
#include <QJsonDocument>
#include <QLabel>
#include <QMenu>
#include <QMenuBar>
#include <QScrollBar>
#include <QSpinBox>
#include <QStatusBar>
#include <QtTest/QTest>
#include <memory>

namespace {
QJsonObject settings() {
    return {{"family", uniedit::terminalFont().family()}, {"size", 18}, {"fit", false},
            {"rows", 25}, {"columns", 80}, {"ui_family", uniedit::terminalFont().family()},
            {"ui_size", 14}, {"ui_match_text", false}};
}

QJsonObject profile(const QJsonObject &display) {
    return {{"schema", 2}, {"name", "Classic"}, {"conflict_policy", "reject"},
            {"shortcuts", QJsonObject{}}, {"panels", QJsonObject{{"dock", "bottom"}}},
            {"dialogs", QJsonObject{{"$display", display}}}};
}
}

class InterfaceFontsTest final : public QObject {
    Q_OBJECT
private slots:
    void initTestCase() { uniedit::applyTerminalTheme(*qApp); }
    void cleanup() { QApplication::setFont(uniedit::terminalFont()); }

    void independentFontsReachExistingAndNewWidgets() {
        uniedit::MainWindow window([](ue_event) { return UE_OK; });
        auto *editor = new ScintillaEditBase;
        uniedit::applyTerminalEditorStyle(editor);
        editor->sends(SCI_SETTEXT, 0, "first\nsecond");
        editor->send(SCI_SETSEL, 9, 2);
        editor->send(SCI_SETSAVEPOINT);
        QCOMPARE(window.addView(1, 1, 1, 1, editor), UE_OK);
        QDialog existing(&window);
        QLabel label(QStringLiteral("Диалог"), &existing);
        auto display = settings();
        display["ui_family"] = QFontDatabase::systemFont(QFontDatabase::GeneralFont).family();
        ue_request request{}; request.arg0 = 1;
        QCOMPARE(window.profile(request, QJsonDocument(profile(display)).toJson()), UE_OK);
        for (const auto *widget : {static_cast<QWidget *>(&window), static_cast<QWidget *>(window.statusBar()),
                                   static_cast<QWidget *>(&existing), static_cast<QWidget *>(&label)}) {
            QTRY_COMPARE(widget->font().family(), display.value("ui_family").toString());
            QTRY_COMPARE(widget->font().pointSize(), 14);
        }
        QCOMPARE(window.menuBar()->font().pointSize(), 14);
        for (const auto *menu : window.findChildren<QMenu *>()) QCOMPARE(menu->font().pointSize(), 14);
        QDialog next(&window);
        QLabel nextLabel(QStringLiteral("Новый диалог"), &next);
        QCOMPARE(nextLabel.font().family(), display.value("ui_family").toString());
        QCOMPARE(nextLabel.font().pointSize(), 14);
        QCOMPARE(editor->font().family(), display.value("family").toString());
        QCOMPARE(editor->send(SCI_STYLEGETSIZEFRACTIONAL, STYLE_DEFAULT), sptr_t(1800));
        QCOMPARE(editor->send(SCI_GETANCHOR), sptr_t(9));
        QCOMPARE(editor->send(SCI_GETCURRENTPOS), sptr_t(2));
        QCOMPARE(editor->send(SCI_GETMODIFY), sptr_t(0));
    }

    void interfaceFollowsTextSizeAndFit() {
        uniedit::MainWindow window([](ue_event) { return UE_OK; });
        auto *editor = new ScintillaEditBase;
        uniedit::applyTerminalEditorStyle(editor);
        QCOMPARE(window.addView(1, 1, 1, 1, editor), UE_OK);
        window.resize(1100, 760); window.show();
        QVERIFY(QTest::qWaitForWindowExposed(&window));
        auto display = settings(); display["ui_match_text"] = true;
        ue_request request{}; request.arg0 = 1;
        QCOMPARE(window.profile(request, QJsonDocument(profile(display)).toJson()), UE_OK);
        QTRY_COMPARE(window.statusBar()->font().pointSize(), 18);
        editor->send(SCI_SETZOOM, 3);
        QTRY_COMPARE(window.statusBar()->font().pointSize(), 21);
        display["ui_match_text"] = false;
        QCOMPARE(window.profile(request, QJsonDocument(profile(display)).toJson()), UE_OK);
        QTRY_COMPARE(window.statusBar()->font().pointSize(), 14);
        QCOMPARE(editor->font().pointSize(), 18);
        display["ui_match_text"] = true; display["fit"] = true;
        QCOMPARE(window.profile(request, QJsonDocument(profile(display)).toJson()), UE_OK);
        QTRY_VERIFY(qAbs(QApplication::font().pointSizeF() - editor->font().pointSizeF() - 3) < 0.01);
        QTest::qWait(100);
        const auto large = editor->font().pointSizeF();
        window.resize(900, 600);
        QTRY_VERIFY(editor->font().pointSizeF() < large);
        QTRY_VERIFY(qAbs(QApplication::font().pointSizeF() - editor->font().pointSizeF() - 3) < 0.01);
        const auto settled = editor->font().pointSizeF();
        QTest::qWait(100);
        QCOMPARE(editor->font().pointSizeF(), settled);
        window.resize(900, 450);
        QTest::qWait(100);
        QCOMPARE(editor->font().pointSizeF(), settled);
        QCOMPARE(QApplication::font().pointSizeF(), settled + 3);
    }

    void dialogSavesIndependentSizeAndCancelsChanges() {
        QWidget owner;
        const auto original = QApplication::font();
        QByteArray result;
        std::unique_ptr<QDialog> dialog(uniedit::profileDialog(&owner, profile(settings()),
            [&](QByteArray bytes) { result = bytes; }));
        auto *family = dialog->findChild<QFontComboBox *>("profile-interface-family");
        auto *size = dialog->findChild<QSpinBox *>("profile-interface-size");
        auto *match = dialog->findChild<QCheckBox *>("profile-interface-match");
        QVERIFY(family && size && match);
        size->setValue(16); match->setChecked(true);
        QVERIFY(!size->isEnabled());
        match->setChecked(false);
        QVERIFY(size->isEnabled()); QCOMPARE(size->value(), 16);
        match->setChecked(true);
        dialog->accept();
        const auto saved = QJsonDocument::fromJson(result).object();
        const auto display = saved.value("dialogs").toObject().value("$display").toObject();
        QCOMPARE(display.value("ui_size").toInt(), 16);
        QCOMPARE(display.value("ui_match_text").toBool(), true);
        QCOMPARE(display.value("ui_family").toString(), family->currentFont().family());
        QCOMPARE(QApplication::font(), original);
        dialog.reset(uniedit::profileDialog(&owner, saved, [&](QByteArray bytes) { result = bytes; }));
        QCOMPARE(dialog->findChild<QSpinBox *>("profile-interface-size")->value(), 16);
        QVERIFY(dialog->findChild<QCheckBox *>("profile-interface-match")->isChecked());
        dialog->findChild<QSpinBox *>("profile-interface-size")->setValue(24);
        dialog->reject();
        QVERIFY(result.isEmpty());
        QCOMPARE(QApplication::font(), original);
    }

    void resultsResizeKeepsTextAndInterfaceFonts() {
        uniedit::MainWindow window([](ue_event) { return UE_OK; });
        auto *editor = new ScintillaEditBase;
        uniedit::applyTerminalEditorStyle(editor);
        QCOMPARE(window.addView(1, 1, 1, 1, editor), UE_OK);
        window.resize(1100, 900); window.show();
        QVERIFY(QTest::qWaitForWindowExposed(&window));
        auto display = settings();
        display["fit"] = true; display["rows"] = 30; display["columns"] = 80;
        display["ui_match_text"] = true;
        auto input = profile(display);
        input["panels"] = QJsonObject{{"dock", "bottom"}, {"results", true}};
        ue_request request{}; request.arg0 = 1;
        QCOMPARE(window.profile(request, QJsonDocument(input).toJson()), UE_OK);
        auto *results = window.findChild<QDockWidget *>("search-results-dock");
        QVERIFY(results);
        window.resizeDocks({results}, {150}, Qt::Vertical);
        QTest::qWait(150);
        const auto rows = editor->viewport()->height() / editor->send(SCI_TEXTHEIGHT, 0);
        const auto text = QByteArray("line\n").repeated(rows - 3);
        editor->sends(SCI_SETTEXT, 0, text.constData());
        QTRY_VERIFY(!editor->verticalScrollBar()->isVisible());
        const auto textFont = editor->font();
        const auto interfaceFont = QApplication::font();
        const auto outerSize = window.size();
        const auto textHeight = editor->viewport()->height();
        window.resizeDocks({results}, {350}, Qt::Vertical);
        QTRY_VERIFY(editor->viewport()->height() < textHeight);
        QTest::qWait(150);
        QVERIFY(editor->verticalScrollBar()->isVisible());
        QCOMPARE(window.size(), outerSize);
        QCOMPARE(editor->font(), textFont);
        QCOMPARE(QApplication::font(), interfaceFont);
        QCOMPARE(window.statusBar()->font().pointSizeF(), interfaceFont.pointSizeF());
        window.addDockWidget(Qt::RightDockWidgetArea, results);
        window.resizeDocks({results}, {400}, Qt::Horizontal);
        QTRY_VERIFY(editor->font().pointSizeF() < textFont.pointSizeF());
        QCOMPARE(window.size(), outerSize);
        const auto narrow = editor->font().pointSizeF();
        results->setFloating(true);
        results->resize(700, 400);
        QTRY_VERIFY(editor->font().pointSizeF() > narrow);
        QTest::qWait(150);
        const auto floatingFont = editor->font();
        const auto floatingInterfaceFont = QApplication::font();
        results->resize(800, 500);
        window.resize(outerSize.width(), outerSize.height() - 150);
        QTest::qWait(150);
        QCOMPARE(editor->font(), floatingFont);
        QCOMPARE(QApplication::font(), floatingInterfaceFont);
    }

    void invalidSettingsLeaveFontUnchanged() {
        uniedit::MainWindow window([](ue_event) { return UE_OK; });
        const auto original = QApplication::font();
        ue_request request{}; request.arg0 = 1;
        const QJsonObject invalid[] = {{{"ui_size", 0}}, {{"ui_size", 14.5}}, {{"ui_family", ""}},
                                       {{"ui_family", true}}, {{"ui_match_text", 1}}};
        for (const auto &fields : invalid) {
            auto display = settings();
            for (auto field = fields.begin(); field != fields.end(); ++field) display[field.key()] = field.value();
            QCOMPARE(window.profile(request, QJsonDocument(profile(display)).toJson()), UE_INVALID);
            QCOMPARE(QApplication::font(), original);
        }
    }
};
QTEST_MAIN(InterfaceFontsTest)
#include "interface_fonts_test.moc"
