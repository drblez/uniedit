#include "ispf_panel.h"
#include "terminal_theme.h"
#include <QApplication>
#include <QAbstractItemView>
#include <QCheckBox>
#include <QComboBox>
#include <QGridLayout>
#include <QLabel>
#include <QLineEdit>
#include <QPlainTextEdit>
#include <QPushButton>
#include <QtTest/QTest>

/** Контракты каркаса ISPF-панели: клавиши, строка сообщения, ширина, поля и флажок. */
class IspfPanelTests final : public QObject {
    Q_OBJECT
  private slots:
    /** Enter и Ctrl+Enter из поля ввода выполняют клавишу Enter. */
    void enterRunsEnterKey() {
        uniedit::IspfPanel panel(nullptr, QStringLiteral("Ввод значения"));
        int runs = 0;
        panel.key(Qt::Key_Return, QStringLiteral("Выполнить"), "key-enter", [&] { ++runs; });
        auto *edit = panel.field(QStringLiteral("Значение . . ."), "input-value");
        panel.show(); QVERIFY(QTest::qWaitForWindowActive(&panel));
        edit->setFocus();
        QTest::keyClick(edit, Qt::Key_Return); QCOMPARE(runs, 1);
        QTest::keyClick(edit, Qt::Key_Enter, Qt::KeypadModifier); QCOMPARE(runs, 2);
        QTest::keyClick(edit, Qt::Key_Return, Qt::ControlModifier); QCOMPARE(runs, 3);
        QVERIFY(panel.isVisible());
    }
    /** В QPlainTextEdit Enter переносит строку, Ctrl+Enter выполняет действие. */
    void plainTextKeepsEnterAndRunsCtrlEnter() {
        uniedit::IspfPanel panel(nullptr, QStringLiteral("Поиск"));
        int runs = 0;
        panel.key(Qt::Key_Return, QStringLiteral("Найти всё"), "search-all", [&] { ++runs; });
        auto *text = new QPlainTextEdit(&panel); panel.body()->addWidget(text, 0, 0);
        panel.show(); QVERIFY(QTest::qWaitForWindowActive(&panel));
        text->setFocus();
        QTest::keyClicks(text, QStringLiteral("a"));
        QTest::keyClick(text, Qt::Key_Return);
        QTest::keyClicks(text, QStringLiteral("b"));
        QCOMPARE(runs, 0); QCOMPARE(text->toPlainText(), QStringLiteral("a\nb"));
        QTest::keyClick(text, Qt::Key_Return, Qt::ControlModifier);
        QCOMPARE(runs, 1); QCOMPARE(text->toPlainText(), QStringLiteral("a\nb"));
    }
    /** F3 и F12 — QShortcut окна панели; отключённая клавиша не выполняется. */
    void functionKeysRunShortcuts() {
        uniedit::IspfPanel panel(nullptr, QStringLiteral("Подтверждение"));
        int exits = 0;
        auto *exit = panel.key(Qt::Key_F3, QStringLiteral("Выход"), "key-f3", [&] { ++exits; });
        panel.key(Qt::Key_F12, QStringLiteral("Отмена"), "key-f12", [&] { panel.reject(); });
        QCOMPARE(exit->text(), QStringLiteral("F3=Выход"));
        auto *edit = panel.field(QStringLiteral("Значение . . ."), "input-value");
        panel.show(); QVERIFY(QTest::qWaitForWindowActive(&panel));
        edit->setFocus();
        QTest::keyClick(edit, Qt::Key_F3); QCOMPARE(exits, 1);
        exit->setEnabled(false);
        QTest::keyClick(edit, Qt::Key_F3); QCOMPARE(exits, 1);
        QTest::keyClick(edit, Qt::Key_F12);
        QCOMPARE(panel.result(), int(QDialog::Rejected)); QVERIFY(!panel.isVisible());
    }
    /** Esc закрывает панель через reject() без действия Enter. */
    void escapeRejects() {
        uniedit::IspfPanel panel(nullptr, QStringLiteral("Выбор кодировки"));
        int runs = 0;
        panel.key(Qt::Key_Return, QStringLiteral("Выбрать"), "key-enter", [&] { ++runs; });
        auto *edit = panel.field(QStringLiteral("Значение . . ."), "input-value");
        panel.show(); QVERIFY(QTest::qWaitForWindowActive(&panel));
        edit->setFocus();
        QTest::keyClick(edit, Qt::Key_Escape);
        QCOMPARE(runs, 0); QCOMPARE(panel.result(), int(QDialog::Rejected)); QVERIFY(!panel.isVisible());
    }
    /** Надпись клавиши нажимается мышью и не забирает фокус у поля. */
    void keyLabelIsClickable() {
        uniedit::IspfPanel panel(nullptr, QStringLiteral("Ввод значения"));
        int runs = 0;
        auto *enter = panel.key(Qt::Key_Return, QStringLiteral("Выполнить"), "key-enter", [&] { ++runs; });
        QCOMPARE(enter->text(), QStringLiteral("Enter=Выполнить"));
        QCOMPARE(enter->property("ispf").toString(), QStringLiteral("key"));
        auto *edit = panel.field(QStringLiteral("Значение . . ."), "input-value");
        panel.show(); QVERIFY(QTest::qWaitForWindowActive(&panel));
        edit->setFocus();
        QTest::mouseClick(enter, Qt::LeftButton);
        QCOMPARE(runs, 1); QCOMPARE(QApplication::focusWidget(), edit);
    }
    /** Строка 2 получает роль оформления; заголовок совпадает с windowTitle. */
    void messageRoles() {
        uniedit::IspfPanel panel(nullptr, QStringLiteral("Поиск"));
        auto *message = panel.findChild<QLabel *>(QStringLiteral("ispf-message")); QVERIFY(message);
        auto *title = panel.findChild<QLabel *>(QStringLiteral("ispf-title")); QVERIFY(title);
        QCOMPARE(title->property("ispf").toString(), QStringLiteral("title"));
        panel.setTitle(QStringLiteral("XPath 1.0"));
        QCOMPARE(title->text(), QStringLiteral("XPath 1.0")); QCOMPARE(panel.windowTitle(), QStringLiteral("XPath 1.0"));
        panel.setCounter(QStringLiteral("Строки 1-8 из 37"));
        QCOMPARE(panel.findChild<QLabel *>(QStringLiteral("ispf-counter"))->text(), QStringLiteral("Строки 1-8 из 37"));
        for (const char *role : {"error", "warning", "info"}) {
            panel.message(QStringLiteral("Укажите каталог поиска."), role);
            QCOMPARE(message->text(), QStringLiteral("Укажите каталог поиска."));
            QCOMPARE(message->property("ispf").toString(), QString::fromLatin1(role));
        }
        panel.message(QString(), nullptr);
        QVERIFY(message->text().isEmpty()); QVERIFY(message->property("ispf").toString().isEmpty());
    }
    /** Ширина панели не меньше 80 колонок шрифта панели. */
    void widthIsEightyColumns() {
        uniedit::IspfPanel panel(nullptr, QStringLiteral("Ввод значения"));
        panel.show(); QVERIFY(QTest::qWaitForWindowExposed(&panel));
        const int columns = 80 * QFontMetrics(panel.font()).horizontalAdvance(QLatin1Char('M'));
        QVERIFY2(panel.width() >= columns, qPrintable(QStringLiteral("%1 < %2").arg(panel.width()).arg(columns)));
        panel.resize(columns / 2, panel.height());
        QVERIFY(panel.width() >= columns);
    }
    /** Надпись поля — buddy; accessibleName без точек-заполнителей. */
    void fieldAccessibleName() {
        uniedit::IspfPanel panel(nullptr, QStringLiteral("Открыть файл"));
        auto *name = panel.field(QStringLiteral("Имя файла . ."), "file-name");
        auto *open = panel.field(QStringLiteral("Открыть… . . . . ."), "profile-open");
        QCOMPARE(name->objectName(), QStringLiteral("file-name"));
        QCOMPARE(name->property("ispf").toString(), QStringLiteral("entry"));
        QCOMPARE(name->accessibleName(), QStringLiteral("Имя файла"));
        QCOMPARE(open->accessibleName(), QStringLiteral("Открыть…"));
        auto *prompt = qobject_cast<QLabel *>(panel.body()->itemAtPosition(0, 0)->widget()); QVERIFY(prompt);
        QCOMPARE(prompt->text(), QStringLiteral("Имя файла . .")); QCOMPARE(prompt->buddy(), name);
        QCOMPARE(prompt->property("ispf").toString(), QStringLiteral("prompt"));
        QCOMPARE(panel.body()->itemAtPosition(1, 1)->widget(), open);
    }
    /** Строка клавиш длиннее 77 колонок переносится между надписями, как в макетах 1, 3 и 4. */
    void keyRowWraps() {
        struct Case {
            QList<std::pair<int, QString>> keys;
            int wrapped; // индекс первой надписи второй строки; -1 — строка одна
        };
        const Case cases[] = {
            {{{Qt::Key_Return, QStringLiteral("Открыть")}, {Qt::Key_Backspace, QStringLiteral("Вверх")},
              {Qt::Key_F7, QStringLiteral("Пред.стр.")}, {Qt::Key_F8, QStringLiteral("След.стр.")},
              {Qt::Key_F3, QStringLiteral("Выход")}, {Qt::Key_F12, QStringLiteral("Отмена")}},
             5},
            {{{Qt::Key_Return, QStringLiteral("Войти")}, {Qt::Key_F6, QStringLiteral("Выбрать")},
              {Qt::Key_Backspace, QStringLiteral("Вверх")}, {Qt::Key_F7, QStringLiteral("Пред.стр.")},
              {Qt::Key_F8, QStringLiteral("След.стр.")}, {Qt::Key_F3, QStringLiteral("Выход")},
              {Qt::Key_F12, QStringLiteral("Отмена")}},
             5},
            {{{Qt::Key_Return, QStringLiteral("Найти всё")}, {Qt::Key_F5, QStringLiteral("Найти далее в текущем")},
              {Qt::Key_F4, QStringLiteral("Список")}, {Qt::Key_F3, QStringLiteral("Выход")},
              {Qt::Key_F12, QStringLiteral("Отмена")}},
             -1}};
        for (const auto &expected : cases) {
            uniedit::IspfPanel panel(nullptr, QStringLiteral("Открыть файл"));
            QList<QPushButton *> buttons;
            for (const auto &[key, label] : expected.keys)
                buttons << panel.key(key, label, "key", {});
            panel.show(); QVERIFY(QTest::qWaitForWindowExposed(&panel));
            const int second = expected.wrapped < 0 ? int(buttons.size()) : expected.wrapped;
            for (int index = 1; index < second; ++index) {
                QCOMPARE(buttons[index]->y(), buttons[0]->y());
                QVERIFY(buttons[index]->x() > buttons[index - 1]->x());
            }
            if (expected.wrapped < 0)
                continue;
            QVERIFY(buttons[second]->y() >= buttons[0]->y() + buttons[0]->height());
            QCOMPARE(buttons[second]->x(), buttons[0]->x());
            for (int index = second + 1; index < buttons.size(); ++index)
                QCOMPARE(buttons[index]->y(), buttons[second]->y());
        }
    }
    /** Флажок Р7: щелчок, пробел и «/» переключают; text() без отметки. */
    void flagToggles() {
        uniedit::IspfPanel panel(nullptr, QStringLiteral("Поиск"));
        auto *box = panel.flag(QStringLiteral("Учитывать регистр"), "search-case");
        panel.body()->addWidget(box, 0, 1);
        // Offscreen-платформа не находит системных шрифтов; встроенный 3270 даёт видимую отметку.
        box->setFont(uniedit::terminalFont());
        panel.show(); QVERIFY(QTest::qWaitForWindowActive(&panel));
        QCOMPARE(box->objectName(), QStringLiteral("search-case"));
        QCOMPARE(box->text(), QStringLiteral("Учитывать регистр")); QVERIFY(!box->isChecked());
        const auto unchecked = box->grab().toImage();
        QTest::mouseClick(box, Qt::LeftButton, {}, QPoint(box->width() - 2, box->height() / 2));
        QVERIFY(box->isChecked());
        QVERIFY(box->grab().toImage() != unchecked);
        box->setFocus();
        QTest::keyClick(box, Qt::Key_Space); QVERIFY(!box->isChecked());
        QTest::keyClick(box, Qt::Key_Slash, Qt::NoModifier); QVERIFY(box->isChecked());
        QTest::keyClick(box, Qt::Key_Slash, Qt::NoModifier); QVERIFY(!box->isChecked());
        const QFontMetrics metrics(box->font());
        QVERIFY(box->sizeHint().width() >= 2 * metrics.horizontalAdvance(QLatin1Char('M')) + metrics.horizontalAdvance(box->text()));
    }
    /** F4 из текстового поля и щелчок по «F4=Список» открывают список панели,
     * хотя фокус стоит не на нём. */
    void f4OpensListFromTextField() {
        uniedit::IspfPanel panel(nullptr, QStringLiteral("Поиск"));
        auto *text = new QPlainTextEdit(&panel); panel.body()->addWidget(text, 0, 0);
        auto *combo = new QComboBox(&panel); combo->addItems({QStringLiteral("Текущий"), QStringLiteral("Каталог")});
        panel.body()->addWidget(combo, 1, 0);
        auto *list = panel.key(Qt::Key_F4, QStringLiteral("Список"), "key-f4", {});
        panel.show(); QVERIFY(QTest::qWaitForWindowActive(&panel));
        text->setFocus();
        QTest::keyClick(text, Qt::Key_F4);
        QTRY_VERIFY(combo->view()->isVisible());
        QCOMPARE(panel.focusWidget(), combo);
        combo->hidePopup(); QTRY_VERIFY(!combo->view()->isVisible());
        text->setFocus();
        list->click();
        QTRY_VERIFY(combo->view()->isVisible());
    }
};
QTEST_MAIN(IspfPanelTests)
#include "ispf_panel_test.moc"
