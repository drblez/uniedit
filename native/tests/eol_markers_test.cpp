#include "terminal_theme.h"
#include "main_window.h"
#include "big_file_view.h"
#include "ScintillaEditBase.h"
#include <QApplication>
#include <QDir>
#include <QFontDatabase>
#include <QtTest/QTest>

namespace {
QImage snapshot(ScintillaEditBase &editor) {
    const auto image = editor.viewport()->grab().toImage();
    return image.scaled(editor.viewport()->size());
}

QRect changedBounds(const QImage &before, const QImage &after, QRect area) {
    QRect bounds;
    for (int y = area.top(); y <= area.bottom(); ++y)
        for (int x = area.left(); x <= area.right(); ++x)
            if (before.pixel(x, y) != after.pixel(x, y))
                bounds = bounds.united(QRect(x, y, 1, 1));
    return bounds;
}

QByteArray representation(ScintillaEditBase *editor, const char *ending) {
    const auto key = reinterpret_cast<uptr_t>(ending);
    QByteArray text(editor->send(SCI_GETREPRESENTATION, key) + 1, '\0');
    editor->sends(SCI_GETREPRESENTATION, key, text.data());
    text.chop(1);
    return text;
}
}

class EOLMarkersTest final : public QObject {
    Q_OBJECT
private slots:
    void initTestCase() { uniedit::applyTerminalTheme(*qApp); }

    void arrows_data() {
        QTest::addColumn<int>("size");
        QTest::addColumn<bool>("light");
        QTest::addColumn<bool>("wrapped");
        QTest::addColumn<bool>("selected");
        for (int size : {6, 12, 24, 72}) {
            QTest::newRow(qPrintable(QStringLiteral("dark-%1").arg(size))) << size << false << false << false;
            QTest::newRow(qPrintable(QStringLiteral("light-wrapped-%1").arg(size))) << size << true << true << false;
        }
        QTest::newRow("selected") << 12 << false << false << true;
    }

    void arrows() {
        QFETCH(int, size);
        QFETCH(bool, light);
        QFETCH(bool, wrapped);
        QFETCH(bool, selected);
        ScintillaEditBase editor;
        editor.send(SCI_SETCODEPAGE, SC_CP_UTF8);
        uniedit::applyTerminalEditorStyle(&editor);
        const auto family = wrapped ? QFontDatabase::systemFont(QFontDatabase::FixedFont).family()
                                    : uniedit::terminalFont().family();
        editor.sends(SCI_STYLESETFONT, STYLE_DEFAULT, family.toUtf8().constData());
        editor.send(SCI_STYLESETSIZE, STYLE_DEFAULT, size);
        if (light) {
            editor.send(SCI_STYLESETBACK, STYLE_DEFAULT, 0xffffff);
            editor.send(SCI_STYLESETFORE, STYLE_DEFAULT, 0x202020);
        }
        editor.send(SCI_STYLECLEARALL);
        editor.send(SCI_SETCARETSTYLE, CARETSTYLE_INVISIBLE);
        for (int margin = 0; margin < 5; ++margin) editor.send(SCI_SETMARGINWIDTHN, margin, 0);
        editor.send(SCI_SETMARGINLEFT, 0, 0);
        const QByteArray prefix(wrapped ? 60 : 2, 'X');
        const auto text = prefix + "\r" + prefix + "\n" + prefix + "\r\n" + prefix;
        editor.sends(SCI_SETTEXT, 0, text.constData());
        editor.send(SCI_EMPTYUNDOBUFFER);
        editor.send(SCI_SETSAVEPOINT);
        if (selected) editor.send(SCI_SETSEL, 0, text.size());
        editor.send(SCI_SETWRAPMODE, wrapped ? SC_WRAP_CHAR : SC_WRAP_NONE);
        const int height = int(editor.send(SCI_TEXTHEIGHT, 0));
        const int cell = int(editor.sends(SCI_TEXTWIDTH, STYLE_DEFAULT, "X"));
        editor.resize(cell * (wrapped ? 40 : 12) + 40, height * (wrapped ? 10 : 6) + 40);
        editor.show();
        QVERIFY(QTest::qWaitForWindowExposed(&editor));
        const auto before = snapshot(editor);
        editor.send(SCI_SETVIEWEOL, true);
        const auto after = snapshot(editor);
        QRect bounds[4];
        for (int line = 0; line < 4; ++line) {
            const auto end = editor.send(SCI_GETLINEENDPOSITION, line);
            const int x = int(editor.send(SCI_POINTXFROMPOSITION, 0, end));
            const int y = int(editor.send(SCI_POINTYFROMPOSITION, 0, end));
            bounds[line] = changedBounds(before, after, QRect(x, y, cell * 3, height));
            if (!selected) QVERIFY(bounds[line].width() <= cell + 1);
        }
        QVERIFY(!bounds[0].isEmpty());
        QVERIFY(!bounds[1].isEmpty());
        QVERIFY(!bounds[2].isEmpty());
        QVERIFY(bounds[3].isEmpty());
        if (!selected) {
            QVERIFY(bounds[0].width() >= bounds[0].height());
            QVERIFY(bounds[1].height() > bounds[1].width());
            QVERIFY(bounds[2].height() > bounds[0].height());
            QVERIFY(qAbs(bounds[2].width() - bounds[0].width()) <= 1);
        }
        QCOMPARE(editor.send(SCI_GETLENGTH), sptr_t(text.size()));
        QByteArray actual(text.size() + 1, '\0');
        editor.sends(SCI_GETTEXT, actual.size(), actual.data());
        actual.chop(1);
        QCOMPARE(actual, text);
        QCOMPARE(editor.send(SCI_GETMODIFY), sptr_t(0));
        QCOMPARE(editor.send(SCI_CANUNDO), sptr_t(0));
        QCOMPARE(editor.send(SCI_GETANCHOR), sptr_t(0));
        QCOMPARE(editor.send(SCI_GETCURRENTPOS), selected ? sptr_t(text.size()) : sptr_t(0));
        editor.send(SCI_SETVIEWEOL, false);
        QCOMPARE(snapshot(editor), before);
        if (size == 24 && !wrapped)
            QVERIFY(after.save(QDir(QCoreApplication::applicationDirPath()).absoluteFilePath(
                QStringLiteral("../../../reports/eol-markers.png"))));
    }

    void replacementKeepsArrows() {
        uniedit::MainWindow window([](ue_event) { return UE_OK; });
        uniedit::NativeController controller({});
        QCOMPARE(controller.attachShell(&window), UE_OK);
        ue_request request{};
        ue_event reply{};
        request.kind = UE_CMD_CREATE_EDITOR;
        request.flags = UE_FULL;
        request.document_id = 17;
        request.expected_revision = 1;
        request.window_generation = 1;
        request.arg0 = 31;
        QCOMPARE(controller.execute(request, {}, reply), UE_OK);
        request.view_handle = reply.view_handle;
        for (int generation : {2, 3}) {
            request.kind = UE_CMD_BEGIN_PROJECTION;
            request.window_generation = generation;
            request.arg0 = 31;
            request.arg1 = 4;
            QCOMPARE(controller.execute(request, {}, reply), UE_OK);
            request.kind = UE_CMD_APPEND_PROJECTION;
            request.arg0 = 0;
            request.arg1 = 0;
            QCOMPARE(controller.execute(request, "XX\r\n", reply), UE_OK);
            request.kind = UE_CMD_FINISH_PROJECTION;
            QCOMPARE(controller.execute(request, {}, reply), UE_OK);
            QCOMPARE(controller.syncShell(request.view_handle), UE_OK);
            auto *editor = window.findChild<ScintillaEditBase *>(QStringLiteral("uniedit-editor-%1").arg(request.view_handle));
            QVERIFY(editor);
            QCOMPARE(representation(editor, "\r\n"), QStringLiteral("↵").toUtf8());
        }
        uniedit::BigFileView browse([](ue_event) { return UE_OK; });
        for (int page = 0; page < 2; ++page) {
            browse.beginPage();
            QCOMPARE(browse.appendFragment(1, 0, 0, "XX\r\n"), UE_OK);
            QCOMPARE(browse.finishPage(), UE_OK);
            QCOMPARE(browse.setWrapEnabled(true), UE_OK);
            QCOMPARE(representation(browse.wrappedEditor(), "\r\n"), QStringLiteral("↵").toUtf8());
        }
    }
};
QTEST_MAIN(EOLMarkersTest)
#include "eol_markers_test.moc"
