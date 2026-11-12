#include "panel_memory.h"
#include "search_dialog.h"
#include "search_transfer.h"
#include <QApplication>
#include <QComboBox>
#include <QJsonDocument>
#include <QLabel>
#include <QLineEdit>
#include <QPlainTextEdit>
#include <QPushButton>
#include <QCheckBox>
#include <QtTest/QTest>
#include <vector>

namespace {
/** Метаданные допущенного запроса панели; пустой объект при отказе допуска. */
QJsonObject granted(uniedit::SearchDialog &dialog) {
    QJsonObject metadata;
    return dialog.grant(uint64_t(8) << 20, metadata) == UE_OK ? metadata : QJsonObject();
}
/** Панель поиска, открытая SearchTransfer и ещё видимая. */
uniedit::SearchDialog *shownDialog() {
    for (auto *widget : QApplication::topLevelWidgets())
        if (auto *dialog = dynamic_cast<uniedit::SearchDialog *>(widget); dialog && dialog->isVisible()) return dialog;
    return nullptr;
}
/** Строка 2 панели. */
QLabel *line2(QWidget *dialog) { return dialog->findChild<QLabel *>(QStringLiteral("ispf-message")); }
} // namespace

/** Контракты настоящего query document/credit/chunk transfer. */
class SearchDialogTests final : public QObject {
    Q_OBJECT
  private slots:
    /** Запомненные значения панелей общие для процесса: каждый тест начинает с умолчаний. */
    void init() { uniedit::loadPanelMemory({}); }
    /** Буфер/диск видны; >256 КиБ Unicode передаются порциями после допуска. */
    void admittedQueryHasNoTransportCutoff() {
        QWidget owner;
        std::vector<ue_event> events;
        uniedit::SearchTransfer transfer(&owner, [&](ue_event event) { events.push_back(event); return UE_OK; });
        ue_request request{}; request.size = sizeof(request); request.major = 1; request.request_id = 77;
        QCOMPARE(transfer.open(request, {}, true, true), UE_OK);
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
        QCOMPARE(transfer.open(request,{},false,false),UE_INVALID);QCOMPARE(transfer.open(request,{},true,true),UE_OK);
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
    /** Enter в поле шаблона переносит строку, Ctrl+Enter выполняет «Найти всё». */
    void patternEnterBreaksLineCtrlEnterRuns() {
        uniedit::SearchDialog dialog(true, false, false, nullptr);
        int prepared = 0;
        dialog.prepareHandler([&](uint64_t) { ++prepared; return UE_OK; });
        dialog.show(); QVERIFY(QTest::qWaitForWindowActive(&dialog));
        auto *pattern = dialog.findChild<QPlainTextEdit *>(QStringLiteral("search-pattern")); QVERIFY(pattern);
        pattern->setFocus();
        QTest::keyClicks(pattern, QStringLiteral("a"));
        QTest::keyClick(pattern, Qt::Key_Return);
        QTest::keyClicks(pattern, QStringLiteral("b"));
        QCOMPARE(prepared, 0); QCOMPARE(pattern->toPlainText(), QStringLiteral("a\nb"));
        QTest::keyClick(pattern, Qt::Key_Return, Qt::ControlModifier);
        QCOMPARE(prepared, 1); QCOMPARE(pattern->toPlainText(), QStringLiteral("a\nb"));
        QCOMPARE(granted(dialog)[QStringLiteral("action")].toString(), QStringLiteral("all"));
    }
    /** Enter в однострочном поле не запускает поиск; подпись Ctrl+Enter действует в любом поле. */
    void enterOutsidePatternRunsMainAction() {
        uniedit::SearchDialog dialog(true, false, true, nullptr);
        int prepared = 0;
        dialog.prepareHandler([&](uint64_t) { ++prepared; return UE_OK; });
        dialog.show(); QVERIFY(QTest::qWaitForWindowActive(&dialog));
        dialog.findChild<QPlainTextEdit *>(QStringLiteral("search-pattern"))->setPlainText(QStringLiteral("x"));
        auto *directory = dialog.findChild<QLineEdit *>(QStringLiteral("search-directory")); QVERIFY(directory);
        QVERIFY(directory->isEnabled());
        directory->setText(QStringLiteral("D:/data"));
        directory->setFocus();
        QTest::keyClick(directory, Qt::Key_Return);
        QCOMPARE(prepared, 0);
        QTest::keyClick(directory, Qt::Key_Return, Qt::ControlModifier);
        QCOMPARE(prepared, 1);
        const auto metadata = granted(dialog);
        QCOMPARE(metadata[QStringLiteral("action")].toString(), QStringLiteral("all"));
        QCOMPARE(metadata[QStringLiteral("scope")].toInt(), 3);
        QCOMPARE(metadata[QStringLiteral("directory")].toString(), QStringLiteral("D:/data"));
    }
    /** F5 — «Найти далее в текущем»; без текущего документа клавиша недоступна. */
    void f5FindsNextInCurrent() {
        {
            uniedit::SearchDialog dialog(true, false, true, nullptr);
            int prepared = 0;
            dialog.prepareHandler([&](uint64_t) { ++prepared; return UE_OK; });
            dialog.show(); QVERIFY(QTest::qWaitForWindowActive(&dialog));
            auto *next = dialog.findChild<QPushButton *>(QStringLiteral("search-next")); QVERIFY(next);
            QCOMPARE(next->text(), QStringLiteral("F5=Найти далее в текущем"));
            auto *pattern = dialog.findChild<QPlainTextEdit *>(QStringLiteral("search-pattern"));
            pattern->setPlainText(QStringLiteral("x")); pattern->setFocus();
            QTest::keyClick(pattern, Qt::Key_F5);
            QCOMPARE(prepared, 1);
            const auto metadata = granted(dialog);
            QCOMPARE(metadata[QStringLiteral("action")].toString(), QStringLiteral("next"));
            QCOMPARE(metadata[QStringLiteral("scope")].toInt(), 1);
        }
        uniedit::SearchDialog dialog(false, true, false, nullptr);
        int prepared = 0;
        dialog.prepareHandler([&](uint64_t) { ++prepared; return UE_OK; });
        dialog.show(); QVERIFY(QTest::qWaitForWindowActive(&dialog));
        QVERIFY(!dialog.findChild<QPushButton *>(QStringLiteral("search-next"))->isEnabled());
        auto *pattern = dialog.findChild<QPlainTextEdit *>(QStringLiteral("search-pattern"));
        pattern->setPlainText(QStringLiteral("x")); pattern->setFocus();
        QTest::keyClick(pattern, Qt::Key_F5);
        QCOMPARE(prepared, 0);
    }
    /** Режим 2 (макет 5): «Каталог», «Кодировка», «Вложенные», F5 и F4 скрыты. */
    void replaceHidesDiskRows() {
        const QStringList disk{QStringLiteral("search-directory"), QStringLiteral("search-encoding"),
                               QStringLiteral("search-recursive"), QStringLiteral("search-browse"),
                               QStringLiteral("search-next"), QStringLiteral("key-f4")};
        const QStringList kept{QStringLiteral("search-pattern"), QStringLiteral("search-replacement"),
                               QStringLiteral("search-scope"), QStringLiteral("search-regexp"),
                               QStringLiteral("search-case"), QStringLiteral("search-word"), QStringLiteral("search-all")};
        {
            uniedit::SearchDialog search(true, true, true, nullptr);
            search.show(); QVERIFY(QTest::qWaitForWindowExposed(&search));
            for (const auto &name : disk) QVERIFY2(search.findChild<QWidget *>(name)->isVisible(), qPrintable(name));
        }
        uniedit::SearchDialog dialog(true, true, false, nullptr, true);
        dialog.show(); QVERIFY(QTest::qWaitForWindowExposed(&dialog));
        for (const auto &name : disk) QVERIFY2(!dialog.findChild<QWidget *>(name)->isVisible(), qPrintable(name));
        for (const auto &name : kept) QVERIFY2(dialog.findChild<QWidget *>(name)->isVisible(), qPrintable(name));
        for (auto *label : dialog.findChildren<QLabel *>())
            if (label->text().startsWith(QStringLiteral("Каталог")) || label->text().startsWith(QStringLiteral("Кодировка")))
                QVERIFY2(!label->isVisible(), qPrintable(label->text()));
        QCOMPARE(dialog.windowTitle(), QStringLiteral("Заменить всё в текущем документе"));
        QCOMPARE(dialog.findChild<QLabel *>(QStringLiteral("ispf-title"))->text(), dialog.windowTitle());
        QCOMPARE(dialog.findChild<QPushButton *>(QStringLiteral("search-all"))->text(),
                 uniedit::executeShortcutName()+QStringLiteral("=Заменить всё в текущем документе"));
        QVERIFY(!dialog.findChild<QComboBox *>(QStringLiteral("search-scope"))->isEnabled());
    }
    /** Строка 2: ошибки ввода красные, отказы допуска жёлтые, справка XPath синяя. */
    void messageLine() {
        {
            uniedit::SearchDialog dialog(true, false, true, nullptr);
            ue_status prepare = UE_BUSY;
            dialog.prepareHandler([&](uint64_t) { return prepare; });
            dialog.show(); QVERIFY(QTest::qWaitForWindowActive(&dialog));
            auto *message = line2(&dialog); QVERIFY(message);
            auto *pattern = dialog.findChild<QPlainTextEdit *>(QStringLiteral("search-pattern"));
            pattern->setFocus();
            QTest::keyClick(pattern, Qt::Key_Return, Qt::ControlModifier);
            QCOMPARE(message->text(), QStringLiteral("Введите текст для поиска."));
            QCOMPARE(message->property("ispf").toString(), QStringLiteral("error"));
            pattern->setPlainText(QStringLiteral("x"));
            QTest::keyClick(pattern, Qt::Key_Return, Qt::ControlModifier);
            QCOMPARE(message->text(), QStringLiteral("Укажите каталог поиска."));
            QCOMPARE(message->property("ispf").toString(), QStringLiteral("error"));
            dialog.findChild<QLineEdit *>(QStringLiteral("search-directory"))->setText(QStringLiteral("D:/data"));
            QTest::keyClick(pattern, Qt::Key_Return, Qt::ControlModifier);
            QCOMPARE(message->text(), QStringLiteral("Поиск ожидает освобождения очереди. Повторите действие."));
            QCOMPARE(message->property("ispf").toString(), QStringLiteral("warning"));
            QVERIFY(dialog.isVisible());
        }
        QWidget owner; std::vector<ue_event> events;
        uniedit::SearchTransfer transfer(&owner, [&](ue_event e) { events.push_back(e); return UE_OK; });
        ue_request request{}; request.size = sizeof(request); request.major = 1; request.request_id = 83; request.arg0 = 1;
        QCOMPARE(transfer.open(request, {}, true, true), UE_OK);
        auto *dialog = shownDialog(); QVERIFY(dialog);
        dialog->findChild<QPlainTextEdit *>(QStringLiteral("search-pattern"))->setPlainText(QStringLiteral("x"));
        dialog->findChild<QLineEdit *>(QStringLiteral("search-directory"))->setText(QString(300000, QChar('d')));
        dialog->findChild<QPushButton *>(QStringLiteral("search-all"))->click();
        QVERIFY(!events.empty()); QVERIFY(!dialog->isVisible());
        ue_event reply{};
        QCOMPARE(transfer.grant(83, uint64_t(8) << 20, reply), UE_RESOURCE);
        QCOMPARE(line2(dialog)->text(), QStringLiteral("Недостаточно ресурса для параметров поиска."));
        QCOMPARE(line2(dialog)->property("ispf").toString(), QStringLiteral("warning"));
        QVERIFY(dialog->isVisible());
        dialog->findChild<QLineEdit *>(QStringLiteral("search-directory"))->setText(QStringLiteral("D:/data"));
        dialog->findChild<QPushButton *>(QStringLiteral("search-all"))->click();
        QCOMPARE(transfer.resolve(83, 1, QStringLiteral("Недостаточно подтверждённой памяти для поискового запроса.").toUtf8()), UE_OK);
        QCOMPARE(line2(dialog)->text(), QStringLiteral("Недостаточно подтверждённой памяти для поискового запроса."));
        QCOMPARE(line2(dialog)->property("ispf").toString(), QStringLiteral("warning"));
        QCOMPARE(transfer.resolve(83, 0, {}), UE_OK);
        request.request_id = 84; request.arg0 = 10;
        QCOMPARE(transfer.open(request, {}, true, true), UE_OK);
        dialog = shownDialog(); QVERIFY(dialog);
        QCOMPARE(dialog->windowTitle(), QStringLiteral("XPath 1.0"));
        QVERIFY(line2(dialog)->text().startsWith(QStringLiteral("XPath 1.0: пути")));
        QCOMPARE(line2(dialog)->property("ispf").toString(), QStringLiteral("info"));
        QVERIFY(dialog->findChild<QCheckBox *>(QStringLiteral("search-case"))->isVisible());
        QCOMPARE(transfer.resolve(84, 0, {}), UE_OK);
    }
    /** Выделенный блок, переданный порциями, попадает в поле запроса до показа панели;
     * область по умолчанию — текущий буфер. */
    void selectionFillsPattern() {
        QWidget owner; std::vector<ue_event> events;
        uniedit::SearchTransfer transfer(&owner, [&](ue_event e) { events.push_back(e); return UE_OK; });
        const QByteArray selection = QString::fromUtf8("строка 1\nстрока 2").toUtf8();
        ue_request request{}; request.size = sizeof(request); request.major = 1; request.request_id = 85;
        request.arg1 = uint64_t(selection.size());
        QCOMPARE(transfer.open(request, selection.left(5), true, true), UE_OK);
        QVERIFY(!shownDialog());
        ue_request part = request; part.flags = 1; part.arg0 = 85; part.arg1 = 4;
        QCOMPARE(transfer.prefill(part, selection.mid(5)), UE_INVALID);
        part.arg1 = 5;
        QCOMPARE(transfer.prefill(part, selection.mid(5)), UE_OK);
        auto *dialog = shownDialog(); QVERIFY(dialog);
        auto *pattern = dialog->findChild<QPlainTextEdit *>(QStringLiteral("search-pattern"));
        QCOMPARE(pattern->toPlainText(), QString::fromUtf8(selection));
        QCOMPARE(pattern->textCursor().selectedText().size(), pattern->toPlainText().size());
        QCOMPARE(dialog->findChild<QComboBox *>(QStringLiteral("search-scope"))->currentData().toInt(), 1);
        QCOMPARE(transfer.resolve(85, 2, {}), UE_OK);
    }
};
QTEST_MAIN(SearchDialogTests)
#include "search_dialog_test.moc"
