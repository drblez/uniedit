#include "dialogs.h"
#include "file_panel.h"
#include "panel_memory.h"
#include "search_dialog.h"
#include <QApplication>
#include <QCheckBox>
#include <QComboBox>
#include <QDir>
#include <QFile>
#include <QFileInfo>
#include <QHeaderView>
#include <QJsonDocument>
#include <QLabel>
#include <QLineEdit>
#include <QPlainTextEdit>
#include <QPushButton>
#include <QScrollBar>
#include <QScreen>
#include <QSpinBox>
#include <QStandardItemModel>
#include <QTableView>
#include <QTemporaryDir>
#include <QTreeView>
#include <QtTest/QTest>
#include <memory>

namespace {
/** Родитель моделирует главное окно приложения для нативных диалогов. */
QWidget *panelOwner = nullptr;
/** Создаёт реальный режим панели поиска без обхода файлов и Go execution. */
std::unique_ptr<uniedit::SearchDialog> searchPanel(int mode) {
  auto panel = std::make_unique<uniedit::SearchDialog>(
      true, true, mode == 1, panelOwner, mode == 2 || mode == 10);
  if (mode == 3 || mode == 4)
    panel->filterMode(mode == 4);
  if (mode == 5 || mode == 6 || mode == 9)
    panel->jsonMode(mode == 5);
  if (mode == 7 || mode == 8)
    panel->xmlMode(mode == 8);
  if (mode == 10)
    panel->xpathMode();
  if (mode == 9) {
    panel->setProperty("uniedit-memory-key", "results-search");
    panel->setPatternCaption(QStringLiteral("Текст в строках выдачи:"));
  }
  panel->setWindowModality(Qt::WindowModal);
  return panel;
}
/** Только пользовательские параметры; ввод операции и контекстная область сюда
 * не входят. */
QJsonObject options(QDialog *panel, bool change) {
  QJsonObject values;
  for (auto *widget : panel->findChildren<QWidget *>()) {
    const auto name = widget->objectName();
    if (name.isEmpty() || name.startsWith("qt_") ||
        widget->property("uniedit-transient").toBool())
      continue;
    if (auto *box = qobject_cast<QCheckBox *>(widget)) {
      if (change)
        box->toggle();
      values.insert(name, box->isChecked());
    } else if (auto *combo = qobject_cast<QComboBox *>(widget)) {
      if (change && combo->count() > 1)
        combo->setCurrentIndex(combo->count() - 1);
      values.insert(name, combo->currentText());
    } else if (auto *spin = qobject_cast<QSpinBox *>(widget)) {
      if (change)
        spin->setValue(47);
      values.insert(name, spin->value());
    } else if (auto *edit = qobject_cast<QLineEdit *>(widget);
               edit && edit->property("uniedit-remember").toBool()) {
      if (change)
        edit->setText(name == "file-mask"
                          ? QStringLiteral("*.log")
                          : QStringLiteral("/tmp/settings-аудит"));
      values.insert(name, edit->text());
    }
  }
  return values;
}
} // namespace

/** Проверяет каждый доступный параметр и надписи всех режимов поисковой панели.
 */
class SettingsAuditTest final : public QObject {
  Q_OBJECT
private:
  /** Настоящий родитель: самостоятельные панели WM вправе размещать плитками. */
  QWidget owner_;
private slots:
  /** Показывает родителя до диалогов, как в приложении. */
  void initTestCase() {
    panelOwner = &owner_;
    owner_.resize(1000, 700);
    owner_.show();
    QVERIFY(QTest::qWaitForWindowActive(&owner_));
  }
  /** Каждый режим получает отдельный набор настроек; сериализация имитирует
   * границу запуска. */
  void everySearchOptionRoundTrips_data() {
    QTest::addColumn<int>("mode");
    for (int i = 0; i <= 10; ++i)
      QTest::newRow(qPrintable(QString::number(i))) << i;
  }
  void everySearchOptionRoundTrips() {
    QFETCH(int, mode);
    uniedit::loadPanelMemory({});
    auto first = searchPanel(mode);
    first->show();
    QVERIFY(QTest::qWaitForWindowActive(first.get()));
    const auto expected = options(first.get(), true);
    QVERIFY(!expected.isEmpty());
    // Учитываем рамку/рабочую область: restoreGeometry вправе уменьшить окно,
    // которое не помещается на экран runner.
    first->resize(QSize(first->width(), first->height() + 20)
                      .boundedTo(first->screen()->availableGeometry().size() - QSize(80, 100)));
    QTest::qWait(50);
    const auto size = first->size();
    first->reject();
    first.reset();
    const auto encoded = QJsonDocument(uniedit::panelMemorySnapshot())
                             .toJson(QJsonDocument::Compact);
    uniedit::loadPanelMemory({});
    uniedit::loadPanelMemory(QJsonDocument::fromJson(encoded).object());
    auto second = searchPanel(mode);
    second->show();
    QVERIFY(QTest::qWaitForWindowActive(second.get()));
    QCOMPARE(options(second.get(), false), expected);
    QTRY_COMPARE(second->size(), size);
    second->reject();
  }
  /** Подпись основного действия, подсказка и реальные Enter/Ctrl+Enter
   * согласованы в каждом режиме. */
  void searchKeyLabelsMatchActions_data() {
    everySearchOptionRoundTrips_data();
  }
  void searchKeyLabelsMatchActions() {
    QFETCH(int, mode);
    uniedit::loadPanelMemory({});
    auto panel = searchPanel(mode);
    int runs = 0;
    panel->prepareHandler([&](uint64_t) {
      ++runs;
      return UE_OK;
    });
    panel->show();
    QVERIFY(QTest::qWaitForWindowActive(panel.get()));
    QTRY_COMPARE(QApplication::activeWindow(), panel.get());
    auto *button = panel->findChild<QPushButton *>("search-all");
    QVERIFY(button &&
            button->text().startsWith(uniedit::executeShortcutName() + "="));
    auto *hint = panel->findChild<QLabel *>("search-key-hint");
    QVERIFY(hint && hint->text().contains(QStringLiteral("Enter")) &&
            hint->text().contains(uniedit::executeShortcutName()));
    auto *pattern = panel->findChild<QPlainTextEdit *>("search-pattern");
    QVERIFY(pattern);
    pattern->setPlainText("a");
    pattern->setFocus();
    QTest::keyClick(pattern, Qt::Key_End);
    QTest::keyClick(pattern, Qt::Key_Return);
    QTest::keyClicks(pattern, "b");
    QCOMPARE(pattern->toPlainText(), QStringLiteral("a\nb"));
    QCOMPARE(runs, 0);
    if (mode == 1)
      panel->findChild<QLineEdit *>("search-directory")
          ->setText(QDir::tempPath());
    QTest::keyClick(pattern, Qt::Key_Return, Qt::ControlModifier);
    QCOMPARE(runs, 1);
  }
  /** Основное сочетание действует из каждого доступного поля/флажка/списка
   * режима. */
  void executeWorksFromEverySearchControl_data() {
    everySearchOptionRoundTrips_data();
  }
  void executeWorksFromEverySearchControl() {
    QFETCH(int, mode);
    const QStringList names{"search-pattern",   "search-replacement",
                            "search-directory", "search-scope",
                            "search-encoding",  "search-recursive",
                            "search-regexp",    "search-case",
                            "search-word",      "search-seconds",
                            "search-all",       "search-next",
                            "key-f3",           "key-f12"};
    int tested = 0;
    for (const auto &name : names) {
      uniedit::loadPanelMemory({});
      auto panel = searchPanel(mode);
      int runs = 0;
      panel->prepareHandler([&](uint64_t) {
        ++runs;
        return UE_OK;
      });
      panel->show();
      QVERIFY(QTest::qWaitForWindowActive(panel.get()));
      QTRY_COMPARE(QApplication::activeWindow(), panel.get());
      auto *widget = panel->findChild<QWidget *>(name);
      if (!widget || !widget->isVisible() || !widget->isEnabled())
        continue;
      panel->findChild<QPlainTextEdit *>("search-pattern")->setPlainText("a");
      panel->findChild<QLineEdit *>("search-directory")
          ->setText(QDir::tempPath());
      widget->setFocus();
      QTest::keyClick(widget, Qt::Key_Return, Qt::ControlModifier);
      QVERIFY2(runs == 1, qPrintable(name));
      ++tested;
    }
    QVERIFY(tested >= 4);
  }
  /** F3/F12/Esc закрывают поиск с фокусом во всех разновидностях полей. */
  void cancelWorksFromEverySearchControl_data() {
    QTest::addColumn<int>("key");
    QTest::newRow("F3") << int(Qt::Key_F3);
    QTest::newRow("F12") << int(Qt::Key_F12);
    QTest::newRow("Esc") << int(Qt::Key_Escape);
  }
  void cancelWorksFromEverySearchControl() {
    QFETCH(int, key);
    const QStringList names{
        "search-pattern", "search-replacement", "search-directory",
        "search-scope",   "search-encoding",    "search-recursive",
        "search-regexp",  "search-case",        "search-word",
        "search-seconds", "search-all",         "key-f3",
        "key-f12"};
    for (int mode : {1, 2})
      for (const auto &name : names) {
        uniedit::loadPanelMemory({});
        auto panel = searchPanel(mode);
        panel->show();
        QVERIFY(QTest::qWaitForWindowActive(panel.get()));
        QTRY_COMPARE(QApplication::activeWindow(), panel.get());
        auto *widget = panel->findChild<QWidget *>(name);
        if (!widget || !widget->isVisible() || !widget->isEnabled())
          continue;
        widget->setFocus();
        QTest::keyClick(widget, Qt::Key(key));
        QVERIFY2(!panel->isVisible(), qPrintable(name));
      }
  }
  /** Буквальные режимы не предлагают regexp; подсказка не путает замену и
   * префиксы XPath. */
  void captionsDescribeAvailableInput() {
    for (int mode = 0; mode <= 10; ++mode) {
      uniedit::loadPanelMemory({});
      auto panel = searchPanel(mode);
      auto *pattern = panel->findChild<QPlainTextEdit *>("search-pattern");
      QString caption;
      for (auto *label : panel->findChildren<QLabel *>())
        if (label->buddy() == pattern)
          caption = label->text();
      QVERIFY(!caption.isEmpty());
      if (mode >= 3 && mode <= 9)
        QVERIFY(!caption.contains(QStringLiteral("выражение")));
      if (mode == 10)
        QVERIFY(caption.contains("XPath"));
      auto *hint = panel->findChild<QLabel *>("search-key-hint");
      QVERIFY(hint);
      QVERIFY(hint->text().contains(QStringLiteral("многострочных")));
      QVERIFY(!hint->text().contains(QStringLiteral("замены")));
      if (mode == 9)
        QVERIFY(caption.contains(QStringLiteral("выдачи")));
    }
  }
  /** Открытие/сохранение/выбор каталога запоминают параметры, размеры и
   * заголовок списка. */
  void everyFileOptionRoundTrips_data() {
    QTest::addColumn<int>("mode");
    for (int i = 0; i < 3; ++i)
      QTest::newRow(qPrintable(QString::number(i))) << i;
  }
  void everyFileOptionRoundTrips() {
    QFETCH(int, mode);
    uniedit::loadPanelMemory({});
    QTemporaryDir dir;
    QVERIFY(dir.isValid());
    auto make = [&] {
      auto p = std::make_unique<uniedit::FilePanel>(
          panelOwner, uniedit::FilePanel::Mode(mode), "files", dir.path());
      p->setObjectName("file-audit");
      p->setWindowModality(Qt::WindowModal);
      return p;
    };
    auto first = make();
    first->show();
    QVERIFY(QTest::qWaitForWindowActive(first.get()));
    const auto expected = options(first.get(), true);
    auto *tree = first->findChild<QTreeView *>("file-list");
    QVERIFY(tree);
    tree->sortByColumn(3, Qt::DescendingOrder);
    first->resize(QSize(first->width(), first->height() + 20)
                      .boundedTo(first->screen()->availableGeometry().size() - QSize(80, 100)));
    QTest::qWait(50);
    const auto size = first->size();
    first->reject();
    first.reset();
    const auto encoded = QJsonDocument(uniedit::panelMemorySnapshot()).toJson();
    uniedit::loadPanelMemory({});
    uniedit::loadPanelMemory(QJsonDocument::fromJson(encoded).object());
    auto second = make();
    second->show();
    QVERIFY(QTest::qWaitForWindowActive(second.get()));
    QCOMPARE(options(second.get(), false), expected);
    QTRY_COMPARE(second->size(), size);
    auto *restored = second->findChild<QTreeView *>("file-list");
    QVERIFY(restored);
    QCOMPARE(restored->header()->sortIndicatorSection(), 3);
    QCOMPARE(restored->header()->sortIndicatorOrder(), Qt::DescendingOrder);
    second->reject();
  }
  /** Backspace редактирует имя/путь; переход вверх действует только в списке.
   */
  void backspaceKeepsFieldEditing() {
    uniedit::loadPanelMemory({});
    QTemporaryDir dir;
    QVERIFY(dir.isValid());
    uniedit::FilePanel panel(nullptr, uniedit::FilePanel::Mode::Save, "save",
                             dir.filePath("ab"));
    panel.show();
    QVERIFY(QTest::qWaitForWindowActive(&panel));
    auto *name = panel.findChild<QLineEdit *>("file-name");
    auto *folder = panel.findChild<QLineEdit *>("file-directory");
    const auto root = folder->text();
    name->setFocus();
    name->setCursorPosition(2);
    QTest::keyClick(name, Qt::Key_Backspace);
    QCOMPARE(name->text(), QStringLiteral("a"));
    QCOMPARE(folder->text(), root);
    auto *tree = panel.findChild<QTreeView *>("file-list");
    tree->setFocus();
    QTest::keyClick(tree, Qt::Key_Backspace);
    QCOMPARE(folder->text(),
             QDir::toNativeSeparators(QFileInfo(dir.path()).path()));
  }
  /** Последняя кодировка и число строк контекста запоминаются, обычный ввод не
   * смешивается с ними. */
  void encodingAndContextRememberValues() {
    uniedit::loadPanelMemory({});
    QWidget owner;
    int completed = 0;
    uniedit::Dialogs dialogs(&owner, [&](ue_event event) {
      if (event.kind == UE_EVENT_DIALOG)
        ++completed;
      if (event.payload_handle)
        ue_payload_free(event.payload_handle);
      return UE_OK;
    });
    uint64_t token = 0;
    auto open = [&](uint64_t kind) -> QDialog * {
      ue_request request{};
      request.size = sizeof(request);
      request.major = UE_ABI_MAJOR;
      request.request_id = ++token;
      request.arg0 = kind;
      if (dialogs.open(request, {}) != UE_OK)
        return nullptr;
      for (auto *panel : owner.findChildren<QDialog *>("uniedit-input-dialog"))
        if (panel->isVisible())
          return panel;
      return nullptr;
    };
    auto *panel = open(5);
    QVERIFY(panel);
    QVERIFY(QTest::qWaitForWindowActive(panel));
    QTest::mouseClick(panel->findChild<QPushButton *>("choice-8"),
                      Qt::LeftButton);
    QTRY_COMPARE(completed, 1);
    const auto saved = QJsonDocument(uniedit::panelMemorySnapshot()).toJson();
    uniedit::loadPanelMemory({});
    uniedit::loadPanelMemory(QJsonDocument::fromJson(saved).object());
    panel = open(5);
    QVERIFY(panel);
    QVERIFY(QTest::qWaitForWindowActive(panel));
    QCOMPARE(panel->findChild<QLineEdit *>("choice-field")->text(),
             QStringLiteral("8"));
    panel->reject();
    QTRY_COMPARE(completed, 2);
    panel = open(13);
    QVERIFY(panel);
    QVERIFY(QTest::qWaitForWindowActive(panel));
    auto *field = panel->findChild<QLineEdit *>("input-value");
    field->setText("42");
    field->setFocus();
    QTest::keyClick(field, Qt::Key_Return);
    QTRY_COMPARE(completed, 3);
    panel = open(13);
    QVERIFY(panel);
    QVERIFY(QTest::qWaitForWindowActive(panel));
    QCOMPARE(panel->findChild<QLineEdit *>("input-value")->text(),
             QStringLiteral("42"));
    panel->reject();
    QTRY_COMPARE(completed, 4);
    panel = open(6);
    QVERIFY(panel);
    QVERIFY(QTest::qWaitForWindowActive(panel));
    QCOMPARE(panel->findChild<QLineEdit *>("input-value")->text(),
             QStringLiteral("1"));
    panel->reject();
    QTRY_COMPARE(completed, 5);
  }
  /** Размеры колонок переживают загрузку профиля после создания widgets. */
  void headerWidthsSurviveProfileReload() {
    uniedit::loadPanelMemory({});
    QJsonObject saved;
    {
      QTableView table;
      QStandardItemModel model(1, 3);
      table.setModel(&model);
      uniedit::installHeaderMemory(table.horizontalHeader(), "audit-table");
      table.horizontalHeader()->resizeSection(0, 317);
      table.horizontalHeader()->resizeSection(1, 117);
      saved = uniedit::panelMemorySnapshot();
    }
    uniedit::loadPanelMemory({});
    QTableView table;
    QStandardItemModel model(1, 3);
    table.setModel(&model);
    uniedit::installHeaderMemory(table.horizontalHeader(), "audit-table");
    uniedit::loadPanelMemory(saved);
    QCOMPARE(table.horizontalHeader()->sectionSize(0), 317);
    QCOMPARE(table.horizontalHeader()->sectionSize(1), 117);
  }
  /** F7/F8 прокручивают список страницами даже при фокусе в имени; F3/F12
   * отменяют. */
  void filePagingAndCancelMatchLabels() {
    uniedit::loadPanelMemory({});
    QTemporaryDir dir;
    QVERIFY(dir.isValid());
    for (int i = 0; i < 150; ++i) {
      QFile file(dir.filePath(QString::number(i) + ".txt"));
      QVERIFY(file.open(QIODevice::WriteOnly));
    }
    uniedit::FilePanel panel(nullptr, uniedit::FilePanel::Mode::Save, "save",
                             dir.filePath("out.txt"));
    panel.show();
    QVERIFY(QTest::qWaitForWindowActive(&panel));
    auto *tree = panel.findChild<QTreeView *>("file-list");
    QVERIFY(tree);
    QTRY_VERIFY(tree->model()->rowCount(tree->rootIndex()) >= 150);
    auto *name = panel.findChild<QLineEdit *>("file-name");
    name->setFocus();
    auto *bar = tree->verticalScrollBar();
    bar->setValue(0);
    QVERIFY(bar->maximum() > 0);
    QTest::keyClick(name, Qt::Key_F8);
    QVERIFY(bar->value() > 0);
    QTest::keyClick(name, Qt::Key_F7);
    QCOMPARE(bar->value(), 0);
    QTest::keyClick(name, Qt::Key_F3);
    QVERIFY(!panel.isVisible());
    panel.show();
    QVERIFY(QTest::qWaitForWindowActive(&panel));
    name->setFocus();
    QTest::keyClick(name, Qt::Key_F12);
    QVERIFY(!panel.isVisible());
  }
  /** Обычный поиск не меняет фиксированные флажки структурных/буквальных
   * режимов. */
  void modesDoNotOverwriteEachOther() {
    uniedit::loadPanelMemory({});
    {
      auto p = searchPanel(0);
      p->show();
      QVERIFY(QTest::qWaitForWindowActive(p.get()));
      options(p.get(), true);
      p->reject();
    }
    for (int mode : {3, 4, 5, 6, 7, 8, 9, 10}) {
      auto p = searchPanel(mode);
      p->show();
      QVERIFY(QTest::qWaitForWindowActive(p.get()));
      QVERIFY(!p->findChild<QCheckBox *>("search-regexp")->isChecked());
      QVERIFY(!p->findChild<QCheckBox *>("search-word")->isChecked());
      if (mode >= 5 && mode <= 9)
        QVERIFY(p->findChild<QCheckBox *>("search-case")->isChecked());
      p->reject();
    }
  }
};
QTEST_MAIN(SettingsAuditTest)
#include "settings_audit_test.moc"
