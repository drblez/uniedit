#include "bridge.h"
#include "command_bar.h"
#include "help.h"
#include <QApplication>
#include <QLineEdit>
#include <QPlainTextEdit>
#include <QtTest/QTest>

/** Проверяет выбор темы справки по фокусу и подстановку действующих сочетаний. */
class HelpTest final : public QObject {
    Q_OBJECT
  private slots:
    /** Виджет внутри командной строки даёт тему Command, посторонний — General. */
    void topicFollowsFocusAncestors() {
        QWidget owner;
        uniedit::CommandBar bar(&owner, [](ue_event) { return UE_OK; }, [] { return ue_request{}; });
        auto *input = bar.findChild<QPlainTextEdit *>(QStringLiteral("command-input"));
        QVERIFY(input);
        QCOMPARE(uniedit::helpTopic(input), uniedit::HelpTopic::Command);
        QLineEdit other;
        QCOMPARE(uniedit::helpTopic(&other), uniedit::HelpTopic::General);
        QCOMPARE(uniedit::helpTopic(nullptr), uniedit::HelpTopic::General);
    }
    /** Текст берёт сочетание из меню, а не по умолчанию; неназначенное — «через меню». */
    void textUsesCurrentShortcuts() {
        const auto shortcut = [](uint64_t id) {
            return id == UE_ACTION_UNDO ? QStringLiteral("Ctrl+Alt+U") : QString();
        };
        const auto editor = uniedit::helpText(uniedit::HelpTopic::Editor, shortcut, QStringLiteral("Рабочее окно"));
        QVERIFY(editor.contains(QStringLiteral("Отменить - Ctrl+Alt+U")));
        QVERIFY(editor.contains(QStringLiteral("Повторить - через меню")));
        QVERIFY(editor.contains(QStringLiteral("Режим: Рабочее окно.")));
        const auto command = uniedit::helpText(uniedit::HelpTopic::Command, shortcut, {});
        QVERIFY(command.contains(QStringLiteral("RESET EXCLUDED")));
        QVERIFY(command.contains(QStringLiteral("LOCATE n")));
    }
};

QTEST_MAIN(HelpTest)
#include "help_test.moc"
