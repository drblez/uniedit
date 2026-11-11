#include "command_bar.h"
#include <QApplication>
#include <QMainWindow>
#include <QPlainTextEdit>
#include <QToolBar>
#include <QtTest/QTest>
#include <vector>

/** Проверяет ввод, session history и порционную передачу без изменения root. */
class CommandBarTest final : public QObject {
  Q_OBJECT
private slots:
  /** UTF-8 >256 КиБ и surrogate seam передаются после admission целиком. */
  void admittedCommandHasNoPayloadCutoff() {
    QWidget owner;
    std::vector<ue_event> events;
    uniedit::CommandBar bar(
        &owner,
        [&](ue_event e) {
          events.push_back(e);
          return UE_OK;
        },
        [] {
          ue_request r{};
          r.view_handle = 7;
          r.document_id = 17;
          r.expected_revision = 3;
          r.window_generation = 4;
          return r;
        });
    auto *input =
        bar.findChild<QPlainTextEdit *>(QStringLiteral("command-input"));
    QVERIFY(input);
    QString text = QStringLiteral("FIND \"") + QString(16376, QChar('a')) +
                   QString::fromUtf8("🙂") + QString(150000, QChar(0x44f)) +
                   QStringLiteral("\"");
    input->setPlainText(text);
    QTest::keyClick(input, Qt::Key_Return);
    QCOMPARE(events.size(), size_t(1));
    const auto event = events[0];
    QCOMPARE(event.kind, uint32_t(UE_EVENT_COMMAND));
    QCOMPARE(event.document_id, uint64_t(17));
    QCOMPARE(event.revision, uint64_t(3));
    QVERIFY(input->isReadOnly());
    ue_request r{};
    ue_event reply{};
    r.kind = UE_CMD_COMMAND_GRANT;
    r.arg0 = event.request_id;
    QCOMPARE(bar.execute(r, {}, reply), UE_RESOURCE);
    QCOMPARE(input->toPlainText(), text);
    r.arg1 = event.arg0 * 3 + event.arg1 * 256 + (2 << 20);
    QCOMPARE(bar.execute(r, {}, reply), UE_OK);
    QByteArray collected;
    uint64_t cursor = 0;
    for (;;) {
      r.kind = UE_CMD_COMMAND_READ;
      r.arg1 = cursor;
      reply = {};
      QCOMPARE(bar.execute(r, {}, reply), UE_OK);
      QByteArray part(64 << 10, 0);
      uint64_t written = 0;
      QCOMPARE(ue_payload_read(reply.payload_handle, 0,
                               reinterpret_cast<uint8_t *>(part.data()),
                               uint64_t(part.size()), &written),
               UE_OK);
      QCOMPARE(ue_payload_free(reply.payload_handle), UE_OK);
      part.resize(qsizetype(written));
      collected.append(part);
      QVERIFY(reply.arg0 >= cursor);
      cursor = reply.arg0;
      if (reply.arg1)
        break;
    }
    QCOMPARE(collected, text.toUtf8());
    QVERIFY(collected.size() > UE_MAX_PAYLOAD_BYTES);
    r.kind = UE_CMD_COMMAND_RESOLVE;
    r.arg1 = 0;
    QCOMPARE(bar.execute(r, {}, reply), UE_OK);
    QVERIFY(input->toPlainText().isEmpty());
    QVERIFY(!input->isReadOnly());
    input->setPlainText(QStringLiteral("draft"));
    QTest::keyClick(input, Qt::Key_Up);
    QCOMPARE(input->toPlainText(), text);
    QTest::keyClick(input, Qt::Key_Down);
    QCOMPARE(input->toPlainText(), QStringLiteral("draft"));
    r.kind = UE_CMD_COMMAND_READ;
    QCOMPARE(bar.execute(r, {}, reply), UE_STALE_HANDLE);
    r = {};
    r.kind = UE_CMD_COMMAND_CLEAR;
    QCOMPARE(bar.execute(r, {}, reply), UE_OK);
    input->setPlainText(QStringLiteral("fresh"));
    QTest::keyClick(input, Qt::Key_Up);
    QCOMPARE(input->toPlainText(), QStringLiteral("fresh"));
    QVERIFY(bar.isHidden());
  }
  /** Tab дополняет известное имя; history нового bar не наследует старый сеанс.
   */
  void completionAndFreshSession() {
    QWidget owner;
    uniedit::CommandBar bar(
        &owner, [](ue_event) { return UE_OK; }, [] { return ue_request{}; });
    auto *input =
        bar.findChild<QPlainTextEdit *>(QStringLiteral("command-input"));
    QVERIFY(input);
    input->setPlainText(QStringLiteral("re"));
    QTest::keyClick(input, Qt::Key_Tab);
    QCOMPARE(input->toPlainText(), QStringLiteral("RESET EXCLUDED "));
    input->setPlainText(QStringLiteral("new"));
    QTest::keyClick(input, Qt::Key_Up);
    QCOMPARE(input->toPlainText(), QStringLiteral("new"));
  }
  /** В панели окна поле показывается целиком и растягивается по ширине: прежний
   * QWidget::setVisible оставлял его обрезанным полосой панели в 21 точку. */
  void toolbarShowsWholeStretchedField() {
    QMainWindow window;
    auto *toolbar = window.addToolBar(QStringLiteral("Командное поле"));
    auto *bar = new uniedit::CommandBar(
        toolbar, [](ue_event) { return UE_OK; }, [] { return ue_request{}; });
    toolbar->addWidget(bar);
    toolbar->hide();
    window.resize(1000, 400);
    window.show();
    ue_request toggle{};
    ue_event reply{};
    toggle.kind = UE_CMD_COMMAND_TOGGLE;
    QCOMPARE(bar->execute(toggle, {}, reply), UE_OK);
    QCOMPARE(reply.arg0, uint64_t(1));
    auto *input =
        bar->findChild<QPlainTextEdit *>(QStringLiteral("command-input"));
    QTRY_VERIFY(input->isVisible());
    QTRY_VERIFY(toolbar->height() >= bar->sizeHint().height());
    QTRY_VERIFY(input->width() > 500);
    QCOMPARE(bar->execute(toggle, {}, reply), UE_OK);
    QCOMPARE(reply.arg0, uint64_t(0));
    QVERIFY(toolbar->isHidden());
  }
};
QTEST_MAIN(CommandBarTest)
#include "command_bar_test.moc"
