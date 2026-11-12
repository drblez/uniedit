#include "bridge.h"
#include "dialogs.h"
#include <QApplication>
#include <QLabel>
#include <QLineEdit>
#include <QPlainTextEdit>
#include <QPushButton>
#include <QScrollArea>
#include <QScrollBar>
#include <QtTest/QTest>
#include <vector>

namespace {
/** Владелец панелей, контроллер Dialogs и полученные им события. */
struct Harness {
    QWidget owner;
    std::vector<ue_event> events;
    uniedit::Dialogs dialogs{&owner, [this](ue_event event) {
                                 events.push_back(event);
                                 return UE_OK;
                             }};
    uint64_t request = 0;
    ~Harness() {
        for (const auto &event : events)
            if (event.payload_handle)
                ue_payload_free(event.payload_handle);
    }
    /** Открывает вид @p kind и возвращает видимую активную панель; nullptr — панель не открылась. */
    QDialog *open(uint64_t kind, const QString &text, const char *name = "uniedit-choice-dialog") {
        ue_request value{};
        value.size = sizeof(value);
        value.major = 1;
        value.request_id = ++request;
        value.arg0 = kind;
        if (dialogs.open(value, text.toUtf8()) != UE_OK)
            return nullptr;
        // Закрытая панель удаляется через deleteLater и до этого носит тот же objectName.
        for (auto *candidate : owner.findChildren<QDialog *>(QString::fromLatin1(name)))
            if (candidate->isVisible())
                return QTest::qWaitForWindowActive(candidate) ? candidate : nullptr;
        return nullptr;
    }
};

QLineEdit *edit(QDialog *panel, const char *name) { return panel->findChild<QLineEdit *>(QString::fromLatin1(name)); }
QPushButton *button(QDialog *panel, const QString &name) { return panel->findChild<QPushButton *>(name); }
QLabel *label(QDialog *panel, const char *name) { return panel->findChild<QLabel *>(QString::fromLatin1(name)); }
/** Подписи строки функциональных клавиш в порядке создания. */
QStringList keys(QDialog *panel) {
    QStringList result;
    for (auto *key : panel->findChildren<QPushButton *>())
        if (key->property("ispf").toString() == QStringLiteral("key"))
            result << key->text();
    return result;
}
/** Подписи пунктов choice-N по порядку номеров. */
QStringList items(QDialog *panel) {
    QStringList result;
    for (int number = 1; auto *item = button(panel, QStringLiteral("choice-%1").arg(number)); ++number)
        result << item->text();
    return result;
}
void enter(QWidget *widget) {
    widget->setFocus();
    QTest::keyClick(widget, Qt::Key_Return);
}
QString payload(const ue_event &event) {
    QByteArray bytes(4096, 0);
    uint64_t written = 0;
    if (ue_payload_read(event.payload_handle, 0, reinterpret_cast<uint8_t *>(bytes.data()), uint64_t(bytes.size()), &written) != UE_OK)
        return {};
    return QString::fromUtf8(bytes.constData(), qsizetype(written));
}

/** Виды панели выбора и число их пунктов. */
const std::pair<uint64_t, int> choiceKinds[] = {{2, 2}, {3, 3}, {4, 1}, {9, 1}, {10, 2}};
} // namespace

/** Панели выбора (виды 2, 3, 4, 9, 10), выбор кодировки (вид 5) и ввод значения (вид 6). */
class DialogsTests final : public QObject {
    Q_OBJECT
  private slots:
    /** Щелчок по пункту choice-N даёт код N. */
    void choiceByClick() {
        Harness harness;
        for (const auto &[kind, count] : choiceKinds) {
            for (int number = 1; number <= count; ++number) {
                auto *panel = harness.open(kind, QStringLiteral("Вопрос"));
                QVERIFY(panel);
                QTest::mouseClick(button(panel, QStringLiteral("choice-%1").arg(number)), Qt::LeftButton);
                QTRY_VERIFY(!harness.events.empty());
                const auto event = harness.events.back();
                harness.events.pop_back();
                QCOMPARE(event.kind, uint32_t(UE_EVENT_DIALOG));
                QCOMPARE(event.arg0, kind);
                QCOMPARE(event.arg1, uint64_t(number));
                QVERIFY(!event.payload_handle);
            }
        }
    }
    /** Номер в поле «Выбор ===>» и Enter дают тот же код, что и щелчок. */
    void choiceByField() {
        Harness harness;
        for (const auto &[kind, count] : choiceKinds) {
            for (int number = 1; number <= count; ++number) {
                auto *panel = harness.open(kind, QStringLiteral("Вопрос"));
                QVERIFY(panel);
                auto *field = edit(panel, "choice-field");
                QCOMPARE(field->text(), QString());
                QCOMPARE(QApplication::focusWidget(), field);
                QTest::keyClicks(field, QStringLiteral(" %1 ").arg(number));
                QTest::keyClick(field, Qt::Key_Return);
                QTRY_VERIFY(!harness.events.empty());
                QCOMPARE(harness.events.back().arg0, kind);
                QCOMPARE(harness.events.back().arg1, uint64_t(number));
                harness.events.pop_back();
            }
        }
    }
    /** Enter без номера — отмена с кодом 0 (для вида 10 — «Позже»). */
    void emptyEnterCancels() {
        Harness harness;
        for (const auto &[kind, count] : choiceKinds) {
            Q_UNUSED(count);
            auto *panel = harness.open(kind, QStringLiteral("Вопрос"));
            QVERIFY(panel);
            enter(edit(panel, "choice-field"));
            QTRY_COMPARE(harness.events.size(), size_t(1));
            QCOMPARE(harness.events[0].arg0, kind);
            QCOMPARE(harness.events[0].arg1, uint64_t(0));
            harness.events.clear();
        }
    }
    /** Неверный номер — красное сообщение в строке 2 без события; панель остаётся открытой. */
    void invalidNumberShowsMessage() {
        const std::pair<uint64_t, QString> cases[] = {
            {2, QStringLiteral("Недопустимый выбор: введите 1 или 2.")},
            {3, QStringLiteral("Недопустимый выбор: введите 1, 2 или 3.")},
            {4, QStringLiteral("Недопустимый выбор: введите 1.")},
            {9, QStringLiteral("Недопустимый выбор: введите 1.")},
            {10, QStringLiteral("Недопустимый выбор: введите 1 или 2.")}};
        Harness harness;
        for (const auto &[kind, error] : cases) {
            auto *panel = harness.open(kind, QStringLiteral("Вопрос"));
            QVERIFY(panel);
            auto *field = edit(panel, "choice-field");
            for (const auto &typed : {QStringLiteral("7"), QStringLiteral("0"), QStringLiteral("x")}) {
                field->setText(typed);
                enter(field);
                QCOMPARE(label(panel, "ispf-message")->text(), error);
                QCOMPARE(label(panel, "ispf-message")->property("ispf").toString(), QStringLiteral("error"));
                QVERIFY(panel->isVisible());
                QCOMPARE(field->text(), typed);
            }
            QTest::qWait(30);
            QVERIFY(harness.events.empty());
            QTest::keyClick(field, Qt::Key_F12);
            QTRY_COMPARE(harness.events.size(), size_t(1));
            QCOMPARE(harness.events[0].arg1, uint64_t(0));
            harness.events.clear();
        }
    }
    /** Заголовки, пункты, подсказки и строки клавиш по макетам 9–13; текст Go — без разметки и полностью виден. */
    void choiceLayout() {
        struct Case {
            uint64_t kind;
            QString title;
            QStringList items;
            QString hint;
            QString cancel;
        };
        const QString cancelHint = QStringLiteral("Enter без номера, F3, F12 или Esc - отмена.");
        const Case cases[] = {
            {2, QStringLiteral("Несохранённые изменения"), {QStringLiteral("1. Сохранить"), QStringLiteral("2. Не сохранять")},
             QStringLiteral("Enter без номера, F3, F12 или Esc - отмена: документ остаётся открытым."), QStringLiteral("F12=Отмена")},
            {3, QStringLiteral("Файл назначения изменён"),
             {QStringLiteral("1. Сохранить отдельную копию"), QStringLiteral("2. Перечитать файл"), QStringLiteral("3. Перезаписать")},
             cancelHint, QStringLiteral("F12=Отмена")},
            {12, QStringLiteral("Файл изменён вне редактора"),
             {QStringLiteral("1. Сохранить как…"), QStringLiteral("2. Перечитать файл")},
             QStringLiteral("F12 или Esc - оставить текущий буфер и его Undo."), QStringLiteral("F12=Отмена")},
            {4, QStringLiteral("Экспорт в файл"), {QStringLiteral("1. Сохранить отдельную копию")}, cancelHint, QStringLiteral("F12=Отмена")},
            {9, QStringLiteral("Подтверждение"), {QStringLiteral("1. Да")}, cancelHint, QStringLiteral("F12=Отмена")},
            {10, QStringLiteral("Незавершённый экспорт"), {QStringLiteral("1. Продолжить"), QStringLiteral("2. Отбросить экспорт")},
             QStringLiteral("Enter без номера, F3, F12 или Esc - позже: решение откладывается."), QStringLiteral("F12=Позже")}};
        const QString text = QStringLiteral("<b>Незавершённый</b> экспорт №12\nD:\\exports\\результаты-поиска.txt\n"
                                            "Продолжить с проверкой сохранённого префикса или отбросить собственный временный вывод? "
                                            "Длинный_путь_без_пробелов_") + QString(120, QLatin1Char('x'));
        Harness harness;
        for (const auto &expected : cases) {
            auto *panel = harness.open(expected.kind, text);
            QVERIFY(panel);
            QCOMPARE(panel->windowTitle(), expected.title);
            QCOMPARE(label(panel, "ispf-title")->text(), expected.title);
            QCOMPARE(items(panel), expected.items);
            QCOMPARE(button(panel, QStringLiteral("choice-1"))->property("ispf").toString(), QStringLiteral("choice"));
            QCOMPARE(keys(panel), (QStringList{QStringLiteral("Enter=Выполнить"), QStringLiteral("F3=Выход"), expected.cancel}));
            bool hint = false;
            for (auto *line : panel->findChildren<QLabel *>())
                hint = hint || line->text() == expected.hint;
            QVERIFY(hint);
            auto *prompt = panel->findChild<QPlainTextEdit *>();
            QVERIFY(prompt);
            QVERIFY(prompt->isReadOnly());
            QCOMPARE(prompt->toPlainText(), text);
            QCOMPARE(prompt->wordWrapMode(), QTextOption::WrapAtWordBoundaryOrAnywhere);
            // Текст переносится и виден целиком: ни у текста, ни у тела панели нет прокрутки.
            QTRY_VERIFY(prompt->height() > 3 * prompt->fontMetrics().height());
            QCOMPARE(prompt->verticalScrollBar()->maximum(), 0);
            QCOMPARE(prompt->horizontalScrollBar()->maximum(), 0);
            QCOMPARE(panel->findChild<QScrollArea *>()->verticalScrollBar()->maximum(), 0);
            QTest::keyClick(edit(panel, "choice-field"), Qt::Key_Escape);
            QTRY_COMPARE(harness.events.size(), size_t(1));
            harness.events.clear();
        }
    }
    /** F3, F12 и Esc закрывают все панели с кодом 0. */
    void cancelKeys() {
        Harness harness;
        const std::pair<uint64_t, const char *> kinds[] = {{2, "uniedit-choice-dialog"}, {3, "uniedit-choice-dialog"},
                                                           {4, "uniedit-choice-dialog"}, {5, "uniedit-input-dialog"},
                                                           {6, "uniedit-input-dialog"},  {9, "uniedit-choice-dialog"},
                                                           {10, "uniedit-choice-dialog"}};
        for (const auto &[kind, name] : kinds) {
            for (const auto key : {Qt::Key_F3, Qt::Key_F12, Qt::Key_Escape}) {
                auto *panel = harness.open(kind, QStringLiteral("Вопрос"), name);
                QVERIFY(panel);
                QTest::keyClick(QApplication::focusWidget(), key);
                QTRY_COMPARE(harness.events.size(), size_t(1));
                QCOMPARE(harness.events[0].arg0, kind);
                QCOMPARE(harness.events[0].arg1, uint64_t(0));
                QVERIFY(!harness.events[0].payload_handle);
                harness.events.clear();
            }
        }
    }
    /** Вид 5: восемь кодировок в две колонки, предзаполнено 1, результат — номер кодировки. */
    void encodingNumber() {
        Harness harness;
        auto *panel = harness.open(5, QStringLiteral("Выберите кодировку открываемых файлов"), "uniedit-input-dialog");
        QVERIFY(panel);
        QCOMPARE(panel->windowTitle(), QStringLiteral("Выбор кодировки"));
        QCOMPARE(items(panel), (QStringList{QStringLiteral("1. UTF-8"), QStringLiteral("2. UTF-8 с BOM"),
                                            QStringLiteral("3. UTF-16 LE с BOM"), QStringLiteral("4. UTF-16 BE с BOM"),
                                            QStringLiteral("5. Windows-1251"), QStringLiteral("6. Windows-1252"),
                                            QStringLiteral("7. KOI8-R"), QStringLiteral("8. CP866")}));
        QCOMPARE(keys(panel), (QStringList{QStringLiteral("Enter=Выбрать"), QStringLiteral("F3=Выход"), QStringLiteral("F12=Отмена")}));
        auto *first = button(panel, QStringLiteral("choice-1")), *fifth = button(panel, QStringLiteral("choice-5"));
        QCOMPARE(fifth->y(), first->y());
        QVERIFY(fifth->x() > first->x() + first->width());
        QCOMPARE(button(panel, QStringLiteral("choice-4"))->x(), first->x());
        QVERIFY(button(panel, QStringLiteral("choice-4"))->y() > first->y());
        auto *field = edit(panel, "choice-field");
        QCOMPARE(field->text(), QStringLiteral("1"));
        enter(field);
        QTRY_COMPARE(harness.events.size(), size_t(1));
        QCOMPARE(harness.events[0].arg0, uint64_t(5));
        QCOMPARE(harness.events[0].arg1, uint64_t(1));
        harness.events.clear();

        panel = harness.open(5, QStringLiteral("Выберите кодировку открываемых файлов"), "uniedit-input-dialog");
        QVERIFY(panel);
        field = edit(panel, "choice-field");
        field->setText(QStringLiteral("9"));
        enter(field);
        QCOMPARE(label(panel, "ispf-message")->text(), QStringLiteral("Недопустимый выбор: введите число от 1 до 8."));
        QVERIFY(harness.events.empty());
        field->setText(QStringLiteral("6"));
        enter(field);
        QTRY_COMPARE(harness.events.size(), size_t(1));
        QCOMPARE(harness.events[0].arg1, uint64_t(6));
        harness.events.clear();

        panel = harness.open(5, QStringLiteral("Выберите кодировку открываемых файлов"), "uniedit-input-dialog");
        QVERIFY(panel);
        QTest::mouseClick(button(panel, QStringLiteral("choice-8")), Qt::LeftButton);
        QTRY_COMPARE(harness.events.size(), size_t(1));
        QCOMPARE(harness.events[0].arg1, uint64_t(8));
    }
    /** Вид 6: поле «Значение» предзаполнено 1, введённый текст передаётся Go без проверки. */
    void inputText() {
        Harness harness;
        auto *panel = harness.open(6, QStringLiteral("Номер исходной строки (начиная с 1)"), "uniedit-input-dialog");
        QVERIFY(panel);
        QCOMPARE(panel->windowTitle(), QStringLiteral("Ввод значения"));
        QCOMPARE(panel->findChild<QPlainTextEdit *>()->toPlainText(), QStringLiteral("Номер исходной строки (начиная с 1)"));
        QCOMPARE(keys(panel), (QStringList{QStringLiteral("Enter=Выполнить"), QStringLiteral("F3=Выход"), QStringLiteral("F12=Отмена")}));
        auto *value = edit(panel, "input-value");
        QCOMPARE(value->text(), QStringLiteral("1"));
        QCOMPARE(value->accessibleName(), QStringLiteral("Значение"));
        QCOMPARE(QApplication::focusWidget(), value);
        value->setText(QStringLiteral("abc"));
        enter(value);
        QTRY_COMPARE(harness.events.size(), size_t(1));
        QCOMPARE(harness.events[0].arg0, uint64_t(6));
        QCOMPARE(harness.events[0].arg1, uint64_t(1));
        QCOMPARE(payload(harness.events[0]), QStringLiteral("abc"));
    }
};
QTEST_MAIN(DialogsTests)
#include "dialogs_test.moc"
