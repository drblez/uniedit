#include "search_dialog.h"
#include "search_transfer.h"
#include <QApplication>
#include <QComboBox>
#include <QJsonDocument>
#include <QPlainTextEdit>
#include <QPushButton>
#include <QCheckBox>
#include <QtTest/QTest>
#include <vector>

/** Контракты настоящего query document/credit/chunk transfer. */
class SearchDialogTests final : public QObject {
    Q_OBJECT
  private slots:
    /** Буфер/диск видны; >256 КиБ Unicode передаются порциями после допуска. */
    void admittedQueryHasNoTransportCutoff() {
        QWidget owner;
        std::vector<ue_event> events;
        uniedit::SearchTransfer transfer(&owner, [&](ue_event event) { events.push_back(event); return UE_OK; });
        ue_request request{}; request.size = sizeof(request); request.major = 1; request.request_id = 77;
        QCOMPARE(transfer.open(request, true, true), UE_OK);
        uniedit::SearchDialog *dialog = nullptr;
        for (auto *widget : QApplication::topLevelWidgets()) if (auto *candidate = dynamic_cast<uniedit::SearchDialog *>(widget)) dialog = candidate;
        QVERIFY(dialog);
        auto *query = dialog->findChild<QPlainTextEdit *>(QStringLiteral("search-pattern")); QVERIFY(query);
        auto *scope = dialog->findChild<QComboBox *>(QStringLiteral("search-scope")); QVERIFY(scope);
        QVERIFY(scope->itemText(0).contains(QStringLiteral("буфер")));
        QVERIFY(scope->itemText(2).contains(QStringLiteral("диске")));
        QString text(16383, QChar('A')); text += QString::fromUtf8("🙂"); text += QString(150000, QChar(0x44f));
        query->setPlainText(text);
        auto *all = dialog->findChild<QPushButton *>(QStringLiteral("search-all")); QVERIFY(all);
        QTest::mouseClick(all, Qt::LeftButton);
        QVERIFY(!events.empty()); QCOMPARE(events.back().kind, uint32_t(UE_EVENT_SEARCH_QUERY));
        QCOMPARE(events.back().arg0, uint64_t(1)); QCOMPARE(events.back().arg1, uint64_t(text.size()) * 4);
        ue_event reply{};
        QCOMPARE(transfer.grant(77, 1, reply), UE_RESOURCE);
        QCOMPARE(transfer.grant(77, uint64_t(text.size()) * 4 + (2 << 20), reply), UE_OK);
        QVERIFY(reply.payload_handle); QCOMPARE(ue_payload_free(reply.payload_handle), UE_OK);
        QByteArray collected;
        uint64_t cursor = 0;
        for (;;) {
            reply = {}; QCOMPARE(transfer.read(77, cursor, reply), UE_OK);
            uint64_t written = 0; QByteArray part(64 << 10, 0);
            if (reply.payload_handle) {
                QCOMPARE(ue_payload_read(reply.payload_handle, 0, reinterpret_cast<uint8_t *>(part.data()), part.size(), &written), UE_OK);
                QCOMPARE(ue_payload_free(reply.payload_handle), UE_OK);
            }
            QVERIFY(written <= 64 << 10); part.resize(qsizetype(written)); collected.append(part);
            QVERIFY(reply.arg0 >= cursor); cursor = reply.arg0;
            if (reply.arg1) break;
        }
        QCOMPARE(collected, text.toUtf8()); QVERIFY(collected.size() > UE_MAX_PAYLOAD_BYTES);
        QCOMPARE(cursor, uint64_t(text.size()));
        QCOMPARE(transfer.resolve(77, 0, {}), UE_OK);
        QCOMPARE(transfer.read(77, 0, reply), UE_STALE_HANDLE);
    }
    /** Replacement имеет независимый cursor и общий credit с pattern; scope
     * фиксирован всем текущим документом, длинная вставка не обрезается. */
    void replacementUsesIndependentAdmittedTransfer() {
        QWidget owner;std::vector<ue_event> events;
        uniedit::SearchTransfer transfer(&owner,[&](ue_event e){events.push_back(e);return UE_OK;});
        ue_request request{};request.size=sizeof(request);request.major=1;request.request_id=79;request.arg0=2;
        QCOMPARE(transfer.open(request,false,false),UE_INVALID);QCOMPARE(transfer.open(request,true,true),UE_OK);
        uniedit::SearchDialog *dialog=nullptr;for(auto *w:QApplication::topLevelWidgets())if(auto *d=dynamic_cast<uniedit::SearchDialog *>(w))dialog=d;QVERIFY(dialog);
        dialog->findChild<QPlainTextEdit *>(QStringLiteral("search-pattern"))->setPlainText(QStringLiteral("(?P<word>test)"));
        const auto text=QString::fromUtf8("${word}$$🙂")+QString(180000,QChar(0x44f));
        dialog->findChild<QPlainTextEdit *>(QStringLiteral("search-replacement"))->setPlainText(text);
        dialog->findChild<QCheckBox *>(QStringLiteral("search-regexp"))->setChecked(true);
        auto *scope=dialog->findChild<QComboBox *>(QStringLiteral("search-scope"));QVERIFY(!scope->isEnabled());QCOMPARE(scope->currentData().toInt(),1);
        dialog->findChild<QPushButton *>(QStringLiteral("search-all"))->click();QVERIFY(!events.empty());
        const auto upper=uint64_t(text.size()+14)*4;QCOMPARE(events.back().arg1,upper);
        ue_event reply{};QCOMPARE(transfer.grant(79,upper+(2<<20),reply),UE_OK);
        uint8_t metadata[2048];uint64_t n=0;QCOMPARE(ue_payload_read(reply.payload_handle,0,metadata,sizeof(metadata),&n),UE_OK);QCOMPARE(ue_payload_free(reply.payload_handle),UE_OK);
        const auto json=QJsonDocument::fromJson(QByteArray(reinterpret_cast<char *>(metadata),qsizetype(n))).object();QCOMPARE(json[QStringLiteral("action")].toString(),QStringLiteral("replace"));
        QByteArray collected;uint64_t cursor=0;
        for(;;){reply={};QCOMPARE(transfer.read(79,cursor,reply,true),UE_OK);if(reply.payload_handle){QByteArray b(64<<10,0);n=0;QCOMPARE(ue_payload_read(reply.payload_handle,0,reinterpret_cast<uint8_t *>(b.data()),uint64_t(b.size()),&n),UE_OK);QCOMPARE(ue_payload_free(reply.payload_handle),UE_OK);b.resize(qsizetype(n));collected.append(b);}cursor=reply.arg0;if(reply.arg1)break;}
        QCOMPARE(collected,text.toUtf8());QVERIFY(collected.size()>UE_MAX_PAYLOAD_BYTES);QCOMPARE(cursor,uint64_t(text.size()));
        QCOMPARE(transfer.resolve(79,0,{}),UE_OK);
    }
};
QTEST_MAIN(SearchDialogTests)
#include "search_dialog_test.moc"
