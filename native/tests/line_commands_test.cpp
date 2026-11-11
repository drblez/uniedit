#include "line_command_gutter.h"
#include <QApplication>
#include <QtTest/QTest>

/** Исходные uint64 IDs и Enter не превращаются в edit delta/read-only правку.
 */
class LineCommandsTest final : public QObject {
  Q_OBJECT
private slots:
  /** Первичный input >256 КиБ остаётся полным; credit предшествует копии. */
  void unboundedFieldAndAdmission() {
    QWidget owner;
    std::vector<ue_event> events;
    uniedit::LineGutterFrame frame;
    frame.binding.document_id = 19;
    frame.binding.expected_revision = 1;
    frame.rows = {{1}};
    uniedit::LineCommandGutter gutter(&owner,
      [&](ue_event e) { events.push_back(e); return UE_OK; }, [&] { return frame; });
    ue_request request{};
    ue_event reply{};
    request.kind = UE_CMD_LINE_TOGGLE; request.arg0 = 1;
    QCOMPARE(gutter.execute(request, {}, reply), UE_OK);
    auto *table = gutter.findChild<QTableWidget *>(QStringLiteral("line-command-fields"));
    QTRY_COMPARE(table->rowCount(), 1);
    const QString text = QStringLiteral("I") + QString(300000, QChar('0')) + QChar('1');
    table->item(0,0)->setText(text);
    QTest::keyClick(table, Qt::Key_Return);
    QTRY_COMPARE(events.size(), size_t(1));
    request.kind = UE_CMD_LINE_GRANT; request.arg0 = events[0].request_id; request.arg1 = 1;
    QVERIFY(gutter.execute(request, {}, reply) != UE_OK);
    request.arg1 = events[0].arg0*3 + (2<<20);
    QCOMPARE(gutter.execute(request, {}, reply), UE_OK);
    QByteArray result;
    request.kind = UE_CMD_LINE_READ; request.arg1 = 0;
    for (;;) {
      QCOMPARE(gutter.execute(request, {}, reply), UE_OK);
      QByteArray chunk(65536, 0); uint64_t written = 0;
      QCOMPARE(ue_payload_read(reply.payload_handle,0,reinterpret_cast<uint8_t *>(chunk.data()),chunk.size(),&written),UE_OK);
      ue_payload_free(reply.payload_handle); chunk.resize(qsizetype(written)); result += chunk;
      QVERIFY(reply.arg0 > request.arg1); request.arg1 = reply.arg0;
      if (reply.arg1) break;
    }
    QCOMPARE(result, QByteArray("1\t")+text.toUtf8()+"\n");
    request.kind = UE_CMD_LINE_RESOLVE; request.arg1 = 0;
    QCOMPARE(gutter.execute(request, {}, reply), UE_OK);
    QCOMPARE(table->item(0,0)->text(), QString());
  }
  /** Frozen batch передаёт источник, а не номера viewport; error сохраняет
   * поля. */
  void globalIDsAndNoEditDelta() {
    QWidget owner;
    std::vector<ue_event> events;
    uniedit::LineGutterFrame frame;
    frame.binding.view_handle = 7;
    frame.binding.document_id = 17;
    frame.binding.expected_revision = 3;
    frame.binding.window_generation = 4;
    frame.rows = {{1}, {uint64_t(1) << 63 | 5}};
    uniedit::LineCommandGutter gutter(
        &owner,
        [&](ue_event e) {
          events.push_back(e);
          return UE_OK;
        },
        [&] { return frame; });
    ue_request request{};
    ue_event reply{};
    request.kind = UE_CMD_LINE_TOGGLE;
    request.arg0 = 1;
    QCOMPARE(gutter.execute(request, {}, reply), UE_OK);
    auto *table =
        gutter.findChild<QTableWidget *>(QStringLiteral("line-command-fields"));
    QVERIFY(table);
    QTRY_COMPARE(table->rowCount(), 2);
    table->item(0, 0)->setText(QStringLiteral("XX"));
    table->item(1, 0)->setText(QStringLiteral("XX"));
    QTest::keyClick(table, Qt::Key_Return);
    QTRY_COMPARE(events.size(), size_t(1));
    const auto event = events[0];
    QCOMPARE(event.kind, uint32_t(UE_EVENT_LINE_COMMAND));
    QCOMPARE(event.document_id, uint64_t(17));
    QCOMPARE(event.revision, uint64_t(3));
    QCOMPARE(event.arg1, uint64_t(2));
    request.kind = UE_CMD_LINE_GRANT;
    request.arg0 = event.request_id;
    request.arg1 = event.arg0 * 3 + event.arg1 * 512 + (2 << 20);
    QCOMPARE(gutter.execute(request, {}, reply), UE_OK);
    request.kind = UE_CMD_LINE_READ;
    request.arg1 = 0;
    QCOMPARE(gutter.execute(request, {}, reply), UE_OK);
    QByteArray data(65536, 0);
    uint64_t written = 0;
    QCOMPARE(ue_payload_read(reply.payload_handle, 0,
                             reinterpret_cast<uint8_t *>(data.data()),
                             data.size(), &written),
             UE_OK);
    ue_payload_free(reply.payload_handle);
    data.resize(qsizetype(written));
    QCOMPARE(data, QByteArray("1\tXX\n") +
                       QByteArray::number((uint64_t(1) << 63) | 5) + "\tXX\n");
    QCOMPARE(reply.arg1, uint64_t(1));
    request.kind = UE_CMD_LINE_RESOLVE;
    request.arg1 = 1;
    QCOMPARE(gutter.execute(request, {}, reply), UE_OK);
    QCOMPARE(table->item(0, 0)->text(), QStringLiteral("XX"));
    request = {};
    request.kind = UE_CMD_LINE_CLEAR;
    QCOMPARE(gutter.execute(request, {}, reply), UE_OK);
  }
  /** Поле ставится поверх колонки номеров вида, а не отдельной колонкой; ввод
   * начинается с первой клавиши в ячейке. */
  void fieldsOverlayLineNumberColumn() {
    QWidget owner;
    owner.resize(400, 300);
    uniedit::LineGutterFrame frame;
    frame.binding.document_id = 21;
    frame.binding.expected_revision = 1;
    frame.rows = {{7}, {8}};
    frame.column = QRect(5, 10, 60, 200);
    uniedit::LineCommandGutter gutter(
        &owner, [](ue_event) { return UE_OK; }, [&] { return frame; });
    ue_request request{};
    ue_event reply{};
    request.kind = UE_CMD_LINE_TOGGLE;
    request.arg0 = 1;
    QCOMPARE(gutter.execute(request, {}, reply), UE_OK);
    QTRY_COMPARE(gutter.geometry(), frame.column);
    auto *table =
        gutter.findChild<QTableWidget *>(QStringLiteral("line-command-fields"));
    QVERIFY(table);
    QTRY_COMPARE(table->rowCount(), 2);
    QVERIFY(table->editTriggers() & QAbstractItemView::AnyKeyPressed);
    QCOMPARE(table->item(1, 0)->data(Qt::UserRole).toULongLong(), qulonglong(8));
    QCOMPARE(table->item(1, 0)->text(), QString());
  }
};
QTEST_MAIN(LineCommandsTest)
#include "line_commands_test.moc"
