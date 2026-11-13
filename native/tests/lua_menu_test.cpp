#include "main_window.h"
#include "file_panel.h"
#include "help.h"
#include <QAction>
#include <QApplication>
#include <QFile>
#include <QLabel>
#include <QLineEdit>
#include <QPushButton>
#include <QTemporaryDir>
#include <QtTest/QTest>

/** Проверяет доступность меню Lua и соответствие Enter тексту выбора скрипта. */
class LuaMenuTest final : public QObject {
 Q_OBJECT
private slots:
 /** Без документа команды зарегистрированы, но изменение текста недоступно. */
 void actionsAndCaptions() {
  uniedit::MainWindow window([](ue_event){return UE_OK;});
  for (const auto id : {58,59,60,61,62}) {
   auto *action=window.findChild<QAction *>(QStringLiteral("action-%1").arg(id));
   QVERIFY(action);QVERIFY(!action->text().isEmpty());QVERIFY(!action->isEnabled());
  }
  const auto help=uniedit::helpText(uniedit::HelpTopic::Scripts,[](uint64_t){return QString();},{});
  QVERIFY(help.contains(QStringLiteral("editor.read()")));QVERIFY(help.contains(QStringLiteral("Undo")));
 }
 /** Неверное расширение не закрывает окно; Enter выбирает один существующий Lua. */
 void scriptPickerEnterAndCancel() {
  QTemporaryDir dir;QVERIFY(dir.isValid());
  for (const auto &name : {QStringLiteral("test.lua"),QStringLiteral("bad.txt")}) {
   QFile file(dir.filePath(name));QVERIFY(file.open(QIODevice::WriteOnly));file.write("-- test");
  }
  QWidget owner;owner.show();QVERIFY(QTest::qWaitForWindowActive(&owner));
  uniedit::FilePanel panel(&owner,uniedit::FilePanel::Mode::Open,QStringLiteral("Lua"),dir.path());
  panel.setObjectName("uniedit-lua-dialog");panel.selectLuaScript();panel.setWindowModality(Qt::WindowModal);
  panel.show();QVERIFY(QTest::qWaitForWindowActive(&panel));QTRY_COMPARE(QApplication::activeWindow(),&panel);
  auto *field=panel.findChild<QLineEdit *>("file-name");QVERIFY(field);
  auto *key=panel.findChild<QPushButton *>("key-enter");QVERIFY(key);QCOMPARE(key->text(),QStringLiteral("Enter=Выполнить"));
  auto *hint=panel.findChild<QLabel *>("file-key-hint");QVERIFY(hint);QVERIFY(hint->text().contains(QStringLiteral(".lua")));
  QCOMPARE(uniedit::helpTopic(field),uniedit::HelpTopic::Scripts);
  field->setText("bad.txt");field->setFocus();QTest::keyClick(field,Qt::Key_Return);QVERIFY(panel.isVisible());QVERIFY(panel.selected().isEmpty());
  field->setText("test.lua");QTest::keyClick(field,Qt::Key_Return);QTRY_VERIFY(!panel.isVisible());QCOMPARE(panel.selected(),QStringList{dir.filePath("test.lua")});
  uniedit::FilePanel canceled(&owner,uniedit::FilePanel::Mode::Open,QStringLiteral("Lua"),dir.path());canceled.setObjectName("uniedit-lua-dialog");canceled.selectLuaScript();canceled.setWindowModality(Qt::WindowModal);canceled.show();QVERIFY(QTest::qWaitForWindowActive(&canceled));QTRY_COMPARE(QApplication::activeWindow(),&canceled);
  QTest::keyClick(&canceled,Qt::Key_F12);QTRY_VERIFY(!canceled.isVisible());QVERIFY(canceled.selected().isEmpty());
 }
};
QTEST_MAIN(LuaMenuTest)
#include "lua_menu_test.moc"
