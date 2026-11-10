#include "bridge.h"
#include "main_window.h"
#include "terminal_theme.h"
#include <QAbstractItemView>
#include <QApplication>
#include <QComboBox>
#include <QHeaderView>
#include <QLabel>
#include <QLineEdit>
#include <QScopeGuard>
#include <QStatusBar>
#include <QTableView>
#include <QToolTip>
#include <QTreeView>
#include <QtEndian>
#include <QtTest/QTest>
#include <limits>

namespace {
/** Метаданные набора результатов schema 1 с заголовком UTF-8 (формат results_test). */
QByteArray resultsState(uint64_t id, uint64_t rows) {
    const auto title = QStringLiteral("Набор %1").arg(id).toUtf8();
    QByteArray bytes(64, 0);
    qToLittleEndian<uint16_t>(1, bytes.data());
    bytes[2] = 3;
    bytes[3] = 1;
    qToLittleEndian<uint32_t>(uint32_t(title.size()), bytes.data() + 4);
    for (const auto &field : {std::pair{8, id}, std::pair{16, uint64_t(1)}, std::pair{24, rows},
                              std::pair{32, rows}, std::pair{40, uint64_t(1)}, std::pair{56, uint64_t(1)}})
        qToLittleEndian<uint64_t>(field.second, bytes.data() + field.first);
    return bytes.append(title);
}
/** Окно оболочки, созданное ue_app_show. */
uniedit::MainWindow *shell() {
    for (auto *widget : QApplication::topLevelWidgets())
        if (auto *window = dynamic_cast<uniedit::MainWindow *>(widget))
            return window;
    return nullptr;
}
/** Класс и objectName виджета для сообщения о несовпадении шрифта. */
QString describe(const QWidget *widget) {
    return QStringLiteral("%1#%2").arg(QString::fromLatin1(widget->metaObject()->className()), widget->objectName());
}
} // namespace

/** Тема 3270 действует на все элементы интерфейса, включая классы, для которых
 * тема платформы задаёт собственный шрифт. Offscreen-тема такого хеша шрифтов
 * не заполняет, поэтому системный шрифт воспроизводится только на платформе windows. */
class TerminalThemeTest final : public QObject {
    Q_OBJECT
  private slots:
    void everyWidgetUsesTerminalFont() {
        ue_handle app = 0;
        QCOMPARE(ue_app_create(1, &app), UE_OK);
        const auto dispose = qScopeGuard([app] { ue_app_dispose(app); });
        QCOMPARE(ue_app_show(app), UE_OK);
        auto *window = shell();
        QVERIFY(window);
        QVERIFY(QTest::qWaitForWindowExposed(window));
        const auto family = uniedit::terminalFont().family();
        QStringList wrong;
        const auto check = [&](const QString &where, const QFont &font) {
            if (font.family() != family)
                wrong << where + QStringLiteral(": ") + font.family();
        };
        // Ключи хеша шрифтов по классам, который заполняет тема платформы.
        for (const char *name : {"QMenu", "QMenuBar", "QMenuItem", "QMessageBox", "QLabel", "QTipLabel",
                                 "QTitleBar", "QStatusBar", "QMdiSubWindowTitleBar", "QDockWidgetTitle",
                                 "QPushButton", "QCheckBox", "QRadioButton", "QToolButton", "QAbstractItemView",
                                 "QListView", "QHeaderView", "QTreeView", "QListBox", "QComboMenuItem",
                                 "QComboLineEdit"})
            check(QStringLiteral("QApplication::font(%1)").arg(QString::fromLatin1(name)), QApplication::font(name));

        QCOMPARE(window->results(UE_CMD_RESULTS_STATE, 0, 0, resultsState(1, 3)), UE_OK);
        const auto message = QStringLiteral("Сообщение статуса");
        QCOMPARE(window->notice(message.toUtf8()), UE_OK);
        auto *combo = new QComboBox(window);
        const auto removeCombo = qScopeGuard([combo] { delete combo; });
        combo->addItems({QStringLiteral("снизу"), QStringLiteral("слева")});
        combo->show();
        combo->showPopup();
        QToolTip::showText(window->mapToGlobal(QPoint(40, 40)), QStringLiteral("Подсказка"), window);
        QCoreApplication::processEvents();

        auto *table = window->findChild<QTableView *>(QStringLiteral("results-table"));
        auto *tree = window->findChild<QTreeView *>(QStringLiteral("structure-tree"));
        auto *fields = window->findChild<QTableView *>(QStringLiteral("line-command-fields"));
        QVERIFY(table && tree && fields);
        QVERIFY(combo->view()->isVisible());
        QCOMPARE(window->statusBar()->currentMessage(), message);
        QWidget *tip = nullptr;
        for (auto *widget : QApplication::allWidgets()) {
            if (widget->inherits("QTipLabel"))
                tip = widget;
            widget->ensurePolished();
            check(describe(widget), widget->font());
        }
        QVERIFY(tip);
        for (auto *widget : std::initializer_list<QWidget *>{table, table->horizontalHeader(), tree, tree->header(),
                                                            fields, combo->view(), tip, window->statusBar()})
            check(QStringLiteral("QApplication::font(%1)").arg(describe(widget)), QApplication::font(widget));
        // Ширина столбца «Строка» задаётся при создании таблицы и должна
        // соответствовать её итоговому шрифту.
        const auto width =
            table->fontMetrics().horizontalAdvance(QString::number(std::numeric_limits<uint64_t>::max())) + 24;
        if (table->columnWidth(1) != width)
            wrong << QStringLiteral("ширина столбца «Строка» %1 вместо %2").arg(table->columnWidth(1)).arg(width);
        QToolTip::hideText();
        combo->hidePopup();
        for (const auto &item : wrong)
            qWarning("%s", qUtf8Printable(item));
        QVERIFY2(wrong.isEmpty(), qUtf8Printable(QStringLiteral("несоответствий шрифту 3270: %1").arg(wrong.size())));
    }
    /** Роли ISPF по свойству ispf задают цвета из terminal::. */
    void ispfRolesUseTerminalColors() {
        ue_handle app = 0;
        QCOMPARE(ue_app_create(1, &app), UE_OK);
        const auto dispose = qScopeGuard([app] { ue_app_dispose(app); });
        for (const auto &role : {std::pair{"title", uniedit::terminal::Cyan}, std::pair{"prompt", uniedit::terminal::Foreground},
                                 std::pair{"text", uniedit::terminal::White}, std::pair{"emphasis", uniedit::terminal::Bright},
                                 std::pair{"error", uniedit::terminal::Red}, std::pair{"warning", uniedit::terminal::Yellow},
                                 std::pair{"info", uniedit::terminal::Blue}}) {
            QLabel label;
            label.setProperty("ispf", QString::fromLatin1(role.first));
            label.ensurePolished();
            QCOMPARE(label.palette().color(QPalette::WindowText), QColor(role.second));
        }
        QLineEdit entry;
        entry.setProperty("ispf", QStringLiteral("entry"));
        entry.ensurePolished();
        QCOMPARE(entry.palette().color(QPalette::Text), QColor(uniedit::terminal::Cyan));
    }
};
QTEST_MAIN(TerminalThemeTest)
#include "terminal_theme_test.moc"
