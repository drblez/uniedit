#include "bridge.h"
#include "dialogs.h"
#include "main_window.h"
#include "big_file_view.h"
#include "terminal_theme.h"
#include "ScintillaEditBase.h"
#include <QAction>
#include <QApplication>
#include <QCheckBox>
#include <QComboBox>
#include <QFontComboBox>
#include <QFontDatabase>
#include <QJsonDocument>
#include <QJsonObject>
#include <QKeySequenceEdit>
#include <QLabel>
#include <QPushButton>
#include <QSpinBox>
#include <QtTest/QTest>

namespace {
/** Видимая панель профиля; закрытая удаляется через deleteLater и до этого носит тот же objectName. */
QDialog *profilePanel(QWidget &owner) {
  for (auto *candidate :
       owner.findChildren<QDialog *>(QStringLiteral("uniedit-profile-dialog")))
    if (candidate->isVisible())
      return candidate;
  return nullptr;
}
/** Надпись, для которой @p widget — buddy. */
QString prompt(QDialog *panel, QWidget *widget) {
  for (auto *label : panel->findChildren<QLabel *>())
    if (label->buddy() == widget)
      return label->text();
  return {};
}
} // namespace

/** Профиль меняет только UI и отвергает весь конфликтующий набор. */
class ProfilesTest final : public QObject {
  Q_OBJECT
private slots:
  void fullScreenActionTogglesWindow() {
    uniedit::MainWindow window([](ue_event) { return UE_OK; });
    window.show();
    auto *action = window.findChild<QAction *>("action-full-screen");
    QVERIFY(action); QCOMPARE(action->shortcut(), QKeySequence(Qt::Key_F11));
    action->trigger(); QVERIFY(window.isFullScreen());
    action->trigger(); QVERIFY(!window.isFullScreen());
  }
  void textSettingsPreserveContentAndFitViewport() {
    uniedit::MainWindow window([](ue_event) { return UE_OK; });
    auto *editor = new ScintillaEditBase;
    uniedit::applyTerminalEditorStyle(editor);
    editor->sends(SCI_SETTEXT, 0, "first\nsecond\n");
    editor->send(SCI_SETSEL, 9, 2);
    editor->send(SCI_SETSAVEPOINT);
    QCOMPARE(window.addView(1, 1, 1, 1, editor), UE_OK);
    window.resize(1100, 760); window.show();
    QVERIFY(QTest::qWaitForWindowExposed(&window));
    const auto family = QFontDatabase::systemFont(QFontDatabase::FixedFont).family();
    QJsonObject settings{{"family", family}, {"size", 18}, {"fit", false},
                         {"rows", 25}, {"columns", 80}, {"whitespace", true},
                         {"endings", true}, {"guides", true}, {"spaces", true},
                         {"tab_width", 8}, {"edge", 100}, {"scroll_past_end", true}};
    QJsonObject profile{{"schema", 2}, {"name", "Classic"}, {"conflict_policy", "reject"},
                        {"shortcuts", QJsonObject{}},
                        {"panels", QJsonObject{{"dock", "bottom"}}},
                        {"dialogs", QJsonObject{{"$display", settings}}}};
    ue_request request{}; request.kind = UE_CMD_PROFILE;
    QCOMPARE(window.profile(request, QJsonDocument(profile).toJson()), UE_OK);
    QCOMPARE(editor->send(SCI_STYLEGETSIZEFRACTIONAL, 0), sptr_t(1200));
    request.arg0 = 1;
    QCOMPARE(window.profile(request, QJsonDocument(profile).toJson()), UE_OK);
    QCOMPARE(editor->font().family(), family);
    QCOMPARE(editor->send(SCI_STYLEGETSIZEFRACTIONAL, 0), sptr_t(1800));
    QCOMPARE(editor->send(SCI_GETVIEWWS), sptr_t(SCWS_VISIBLEALWAYS));
    QCOMPARE(editor->send(SCI_GETVIEWEOL), sptr_t(1));
    QCOMPARE(editor->send(SCI_GETINDENTATIONGUIDES), sptr_t(SC_IV_LOOKBOTH));
    QCOMPARE(editor->send(SCI_GETTABWIDTH), sptr_t(8));
    QCOMPARE(editor->send(SCI_GETUSETABS), sptr_t(0));
    QCOMPARE(editor->send(SCI_GETEDGECOLUMN), sptr_t(100));
    QCOMPARE(editor->send(SCI_GETENDATLASTLINE), sptr_t(0));
    QCOMPARE(editor->send(SCI_GETANCHOR), sptr_t(9));
    QCOMPARE(editor->send(SCI_GETCURRENTPOS), sptr_t(2));
    QCOMPARE(editor->send(SCI_GETMODIFY), sptr_t(0));

    settings["fit"] = true;
    profile["dialogs"] = QJsonObject{{"$display", settings}};
    QCOMPARE(window.profile(request, QJsonDocument(profile).toJson()), UE_OK);
    QTest::qWait(50);
    const auto large = editor->font().pointSizeF();
    window.resize(800, 600);
    QTRY_VERIFY(editor->font().pointSizeF() < large);
    int inset = int(editor->send(SCI_GETMARGINLEFT) + editor->send(SCI_GETMARGINRIGHT));
    for (int margin = 0; margin < 5; ++margin) inset += int(editor->send(SCI_GETMARGINWIDTHN, margin));
    QVERIFY(editor->sends(SCI_TEXTWIDTH, STYLE_DEFAULT, "M") * 80 <= editor->viewport()->width() - inset);
    QVERIFY(editor->send(SCI_TEXTHEIGHT, 0) * 25 <= editor->viewport()->height());
    QCOMPARE(editor->send(SCI_GETLENGTH), sptr_t(13));
    QCOMPARE(editor->send(SCI_GETANCHOR), sptr_t(9));
    QCOMPARE(editor->send(SCI_GETCURRENTPOS), sptr_t(2));
    QCOMPARE(editor->send(SCI_GETMODIFY), sptr_t(0));

    auto *browse = new uniedit::BigFileView([](ue_event) { return UE_OK; });
    QCOMPARE(window.addView(2, 2, 1, 1, browse), UE_OK);
    QVERIFY(browse->font().pointSizeF() < 18);
    QCOMPARE(browse->setWrapEnabled(true), UE_OK);
    QTest::qWait(50);
    QCOMPARE(browse->wrappedEditor()->send(SCI_GETVIEWWS), sptr_t(SCWS_VISIBLEALWAYS));
    auto *next = new ScintillaEditBase;
    uniedit::applyTerminalEditorStyle(next);
    QCOMPARE(window.replaceView(1, 3, 1, 1, 2, next), UE_OK);
    QCOMPARE(next->font().family(), family);
    QCOMPARE(next->send(SCI_GETTABWIDTH), sptr_t(8));
    settings["rows"] = 0;
    profile["dialogs"] = QJsonObject{{"$display", settings}};
    QCOMPARE(window.profile(request, QJsonDocument(profile).toJson()), UE_INVALID);
    QCOMPARE(next->send(SCI_GETTABWIDTH), sptr_t(8));
  }
  /** F3 для поиска и Ctrl+G для перехода остаются различными при любой теме Qt.
   * GTK3 задаёт FindNext=Ctrl+G, поэтому StandardKey здесь недостаточно. */
  void findNextUsesPortableF3() {
    uniedit::MainWindow window([](ue_event) { return UE_OK; });
    auto *findNext = window.findChild<QAction *>("action-16");
    auto *goToLine = window.findChild<QAction *>("action-25");
    QVERIFY(findNext);
    QVERIFY(goToLine);
    QCOMPARE(findNext->shortcut(), QKeySequence(Qt::Key_F3));
    QCOMPARE(goToLine->shortcut(), QKeySequence(Qt::CTRL | Qt::Key_G));
  }
  /** Validation не изменяет keys/panels; apply не посылает edit delta. */
  void conflictsAndPureUI() {
    std::vector<ue_event> events;
    uniedit::MainWindow window([&](ue_event e) {
      events.push_back(e);
      return UE_OK;
    });
    QJsonObject p{{"schema", 1},
                  {"name", "ISPF Enhanced"},
                  {"conflict_policy", "reject"},
                  {"shortcuts", QJsonObject{}},
                  {"panels", QJsonObject{{"commands", true},
                                         {"lines", true},
                                         {"results", true},
                                         {"dock", "right"}}}};
    ue_request request{};
    request.kind = UE_CMD_PROFILE;
    auto *save = window.findChild<QAction *>("action-4");
    QVERIFY(save);
    const auto original = save->shortcut();
    QCOMPARE(window.profile(request, QJsonDocument(p).toJson()), UE_OK);
    QVERIFY(window.property("uniedit-profile").isNull());
    request.arg0 = 1;
    QCOMPARE(window.profile(request, QJsonDocument(p).toJson()), UE_OK);
    QCOMPARE(window.property("uniedit-profile").toString(),
             QStringLiteral("ISPF Enhanced"));
    for (const auto &key : {QStringLiteral("Ctrl+S"), QStringLiteral("Alt+F4"),
                            QStringLiteral("Meta+Q")}) {
      p["shortcuts"] = QJsonObject{{"5", key}};
      QCOMPARE(window.profile(request, QJsonDocument(p).toJson()), UE_INVALID);
      QCOMPARE(save->shortcut(), original);
    }
    QCOMPARE(events.size(), size_t(0));
  }
  /** Панель «Профиль и клавиши» (макет 16) возвращает прежний JSON: dock в
   * данных bottom/left/right, в shortcuts — входные и изменённые поля. */
  void dialogKeepsJson() {
    QWidget owner;
    std::vector<ue_event> events;
    uniedit::Dialogs dialogs(&owner, [&](ue_event event) {
      events.push_back(event);
      return UE_OK;
    });
    const QJsonObject input{
        {"schema", 1},
        {"name", "Classic"},
        {"conflict_policy", "reject"},
        {"shortcuts", QJsonObject{{"4", "Ctrl+S"}}},
        {"panels", QJsonObject{{"commands", false},
                               {"lines", false},
                               {"results", true},
                               {"dock", "right"}}}};
    ue_request request{};
    request.size = sizeof(request);
    request.major = 1;
    request.request_id = 1;
    request.arg0 = 11;
    QCOMPARE(dialogs.open(request, QJsonDocument(input).toJson()), UE_OK);
    auto *panel = profilePanel(owner);
    QVERIFY(panel);
    QVERIFY(QTest::qWaitForWindowActive(panel));
    QCOMPARE(panel->windowTitle(), QStringLiteral("Настройки редактора"));
    QStringList keys;
    for (auto *button : panel->findChildren<QPushButton *>())
      if (button->property("ispf").toString() == QStringLiteral("key"))
        keys << button->text();
    QCOMPARE(keys, (QStringList{"Enter=Применить", "F4=Список", "F3=Выход",
                                "F12=Отмена"}));
    auto *name = panel->findChild<QComboBox *>("profile-name");
    QCOMPARE(name->currentText(), QStringLiteral("Classic"));
    QCOMPARE(prompt(panel, name), QStringLiteral("Профиль . . . . . . ."));
    auto *dock = panel->findChild<QComboBox *>("profile-dock");
    QCOMPARE(prompt(panel, dock), QStringLiteral("Расположение выдачи ."));
    QCOMPARE(dock->count(), 3);
    QCOMPARE(dock->itemText(0), QStringLiteral("снизу"));
    QCOMPARE(dock->itemText(1), QStringLiteral("слева"));
    QCOMPARE(dock->itemText(2), QStringLiteral("справа"));
    QCOMPARE(dock->currentText(), QStringLiteral("справа"));
    auto *commands = panel->findChild<QCheckBox *>("profile-commands");
    auto *lines = panel->findChild<QCheckBox *>("profile-lines");
    auto *results = panel->findChild<QCheckBox *>("profile-results");
    QCOMPARE(commands->text(), QStringLiteral("Command ===>"));
    QCOMPARE(prompt(panel, commands), QStringLiteral("Панели  . . . . . . ."));
    QVERIFY(!commands->isChecked());
    QVERIFY(!lines->isChecked());
    QVERIFY(results->isChecked());
    auto *family = panel->findChild<QFontComboBox *>("profile-font-family");
    auto *size = panel->findChild<QSpinBox *>("profile-font-size");
    auto *fit = panel->findChild<QCheckBox *>("profile-font-fit");
    auto *rows = panel->findChild<QSpinBox *>("profile-font-rows");
    auto *columns = panel->findChild<QSpinBox *>("profile-font-columns");
    QVERIFY(family && size && fit && rows && columns);
    QVERIFY(size->isEnabled()); QVERIFY(!rows->isEnabled());
    size->setValue(16); fit->setChecked(true);
    QVERIFY(!size->isEnabled()); QVERIFY(rows->isEnabled());
    rows->setValue(40); columns->setValue(120);
    // 14 полей в порядке configurable[]: 7 слева, 7 справа.
    const int ids[] = {UE_ACTION_NEW,       UE_ACTION_OPEN,      UE_ACTION_SAVE,
                       UE_ACTION_UNDO,      UE_ACTION_REDO,      UE_ACTION_SELECT_ALL,
                       UE_ACTION_COPY,      UE_ACTION_CUT,       UE_ACTION_PASTE,
                       UE_ACTION_FIND,      UE_ACTION_FIND_NEXT, UE_ACTION_REPLACE,
                       UE_ACTION_GOTO_LINE, UE_ACTION_COMMAND};
    QCOMPARE(panel->findChildren<QKeySequenceEdit *>().size(), qsizetype(14));
    QList<QKeySequenceEdit *> edits;
    for (const int id : ids) {
      edits << panel->findChild<QKeySequenceEdit *>(
          QStringLiteral("profile-key-%1").arg(id));
      QVERIFY(edits.back());
    }
    for (int index = 0; index < 14; ++index) {
      auto *edit = edits[index], *top = edits[index < 7 ? 0 : 7];
      QCOMPARE(edit->x(), top->x());
      if (index % 7)
        QVERIFY(edit->y() > edits[index - 1]->y());
      else
        QCOMPARE(edit->y(), edits[0]->y());
    }
    QVERIFY(edits[7]->x() > edits[0]->x() + edits[0]->width());
    QCOMPARE(prompt(panel, edits[0]), QStringLiteral("Новый . . . . . . ."));
    QCOMPARE(prompt(panel, edits[13]), QStringLiteral("Command ===> . . . . ."));
    QCOMPARE(edits[13]->accessibleName(), QStringLiteral("Command ===>"));
    QCOMPARE(edits[2]->keySequence(), QKeySequence(QStringLiteral("Ctrl+S")));

    name->setCurrentText(QStringLiteral("ISPF Enhanced"));
    QVERIFY(commands->isChecked());
    QVERIFY(lines->isChecked());
    dock->setCurrentIndex(1);
    edits[3]->setKeySequence(QKeySequence(QStringLiteral("Ctrl+K")));
    panel->findChild<QPushButton *>("key-enter")->click();
    QTRY_COMPARE(events.size(), size_t(1));
    QCOMPARE(events[0].arg0, uint64_t(11));
    QCOMPARE(events[0].arg1, uint64_t(1));
    QByteArray bytes(4096, 0);
    uint64_t written = 0;
    QCOMPARE(ue_payload_read(events[0].payload_handle, 0,
                             reinterpret_cast<uint8_t *>(bytes.data()),
                             uint64_t(bytes.size()), &written),
             UE_OK);
    ue_payload_free(events[0].payload_handle);
    bytes.truncate(qsizetype(written));
    const QJsonObject expected{
        {"schema", 2},
        {"name", "ISPF Enhanced"},
        {"conflict_policy", "reject"},
        {"shortcuts", QJsonObject{{"4", "Ctrl+S"},
                                  {QString::number(UE_ACTION_UNDO), "Ctrl+K"}}},
        {"panels", QJsonObject{{"commands", true},
                               {"lines", true},
                               {"results", true},
                               {"dock", "left"}}}};
    auto actual=QJsonDocument::fromJson(bytes).object();
    QVERIFY(actual.value("dialogs").isObject());
    const auto display = actual.value("dialogs").toObject().value("$display").toObject();
    QCOMPARE(display.value("family").toString(), family->currentFont().family());
    QCOMPARE(display.value("size").toInt(), 16);
    QCOMPARE(display.value("fit").toBool(), true);
    QCOMPARE(display.value("rows").toInt(), 40);
    QCOMPARE(display.value("columns").toInt(), 120);
    actual.remove("dialogs");
    QCOMPARE(actual, expected);

    request.request_id = 2;
    QCOMPARE(dialogs.open(request, QJsonDocument(input).toJson()), UE_OK);
    QTRY_VERIFY(profilePanel(owner));
    panel = profilePanel(owner);
    QVERIFY(QTest::qWaitForWindowActive(panel));
    QTest::keyClick(QApplication::focusWidget(), Qt::Key_F12);
    QTRY_COMPARE(events.size(), size_t(2));
    QCOMPARE(events[1].arg1, uint64_t(0));
    QVERIFY(!events[1].payload_handle);
  }
};
QTEST_MAIN(ProfilesTest)
#include "profiles_test.moc"
