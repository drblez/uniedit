#include "results_model.h"
#include "results_panel.h"
#include <QApplication>
#include <QDir>
#include <QLineEdit>
#include <QPushButton>
#include <QScopeGuard>
#include <QTabWidget>
#include <QTableView>
#include <QtEndian>
#include <QtTest/QTest>
#include <vector>
#include <algorithm>

namespace {
/** Записывает LE uint64 в заранее выделенный тестовый header. */
void put(QByteArray &data, int offset, uint64_t value) { qToLittleEndian<uint64_t>(value, data.data() + offset); }
/** Независимый oracle transport metadata с огромными точными счётчиками. */
QByteArray metadata(uint64_t id, uint64_t rows, uint64_t sequence = 1, uint8_t actuality = 1) {
    const auto title = QStringLiteral("Набор %1").arg(id).toUtf8();
    QByteArray bytes(64, 0); qToLittleEndian<uint16_t>(1, bytes.data());
    bytes[2] = 3; bytes[3] = char(actuality); qToLittleEndian<uint32_t>(uint32_t(title.size()), bytes.data() + 4);
    put(bytes, 8, id); put(bytes, 16, 1); put(bytes, 24, rows); put(bytes, 32, rows);
    put(bytes, 40, 1); put(bytes, 56, sequence); bytes.append(title); return bytes;
}
/** Строит bounded page schema без вызова production encoder Go. */
QByteArray page(uint64_t id, uint64_t first, uint32_t count, uint64_t sequence = 1, bool dense = false) {
    QByteArray bytes(48, 0); qToLittleEndian<uint16_t>(1, bytes.data());
    put(bytes, 8, id); put(bytes, 16, 1); put(bytes, 24, sequence); put(bytes, 32, first);
    qToLittleEndian<uint32_t>(count, bytes.data() + 40);
    const QByteArray source = QStringLiteral("/данные/пример.log").toUtf8();
    const QByteArray text = dense ? QString(256, QChar(0x44f)).toUtf8() : QStringLiteral("яERROR").toUtf8();
    for (uint32_t i = 0; i < count; ++i) {
        QByteArray header(48, 0); put(header, 0, first + i); put(header, 8, 1);
        put(header, 16, (uint64_t(1) << 55) + first + i + 1); put(header, 24, 1);
        qToLittleEndian<uint32_t>(uint32_t(text.size()), header.data() + 32);
        qToLittleEndian<uint32_t>(uint32_t(source.size()), header.data() + 36);
        qToLittleEndian<uint32_t>(1, header.data() + 40);
        bytes.append(header).append(source).append(text);
        char span[8]; qToLittleEndian<uint32_t>(dense ? 0 : 2, span);
        qToLittleEndian<uint32_t>(dense ? 2 : 7, span + 4); bytes.append(span, 8);
    }
    return bytes;
}
/** Страница из одной строки с заданными байтами preview и UTF-8 spans. */
QByteArray rowPage(uint64_t id, const QByteArray &text, const QList<QPair<uint32_t, uint32_t>> &spans) {
    QByteArray bytes(48, 0); qToLittleEndian<uint16_t>(1, bytes.data());
    put(bytes, 8, id); put(bytes, 16, 1); put(bytes, 24, 1); put(bytes, 32, 0);
    qToLittleEndian<uint32_t>(1, bytes.data() + 40);
    const QByteArray source = QByteArrayLiteral("binary.bin");
    QByteArray header(48, 0); put(header, 8, 1); put(header, 16, 1); put(header, 24, uint64_t(spans.size()));
    qToLittleEndian<uint32_t>(uint32_t(text.size()), header.data() + 32);
    qToLittleEndian<uint32_t>(uint32_t(source.size()), header.data() + 36);
    qToLittleEndian<uint32_t>(uint32_t(spans.size()), header.data() + 40);
    bytes.append(header).append(source).append(text);
    for (const auto &span : spans) {
        char range[8]; qToLittleEndian<uint32_t>(span.first, range); qToLittleEndian<uint32_t>(span.second, range + 4);
        bytes.append(range, 8);
    }
    return bytes;
}
} // namespace

/** Контракты настоящей Qt model/panel без файлового доступа в GUI. */
class ResultsTests final : public QObject {
    Q_OBJECT
  private slots:
    /** Даже terminal metadata не могут объявить область с пропуском полной. */
    void skippedAreaCannotBeCompleted() {
        auto bytes=metadata(93,1);put(bytes,48,1);uniedit::ResultsState state;
        QCOMPARE(uniedit::decodeResultsState(bytes,state),UE_INVALID);
        bytes[2]=5;QCOMPARE(uniedit::decodeResultsState(bytes,state),UE_OK);QCOMPARE(state.skips,uint64_t(1));
    }
    /** uint64 ordinals, grouping, Unicode spans, late fence и swap готовой страницы. */
    void virtualWindowKeepsOldPreviewUntilReady() {
        std::vector<ue_event> events;
        uniedit::ResultsModel model([&](ue_event event) { events.push_back(event); return UE_OK; });
        uniedit::ResultsState state;
        const auto far = uint64_t(1) << 54;
        QCOMPARE(uniedit::decodeResultsState(metadata(1, far + 100), state), UE_OK);
        QCOMPARE(model.applyState(state), UE_OK); QCOMPARE(model.rowCount(), 4096);
        QVERIFY(!model.data(model.index(0, 2)).isValid()); QCOMPARE(events.size(), size_t(1));
        QCOMPARE(events.back().kind, uint32_t(UE_EVENT_RESULTS)); QCOMPARE(events.back().request_id, uint64_t(128));
        QCOMPARE(model.applyPage(page(1, 0, 2)), UE_OK);
        QCOMPARE(model.data(model.index(0, 2)).toString(), QStringLiteral("яERROR"));
        QCOMPARE(model.data(model.index(0, 1)).toString(), QString::number((uint64_t(1) << 55) + 1));
        QVERIFY(model.data(model.index(1, 0)).toString().isEmpty());
        QCOMPARE(model.highlights(model.index(0, 2)), (QList<QPair<int,int>>{{1,6}}));
        model.requestWindow(far);
        QCOMPARE(model.firstRow(), uint64_t(0));
        QCOMPARE(model.data(model.index(0, 2)).toString(), QStringLiteral("яERROR"));
        QCOMPARE(events.back().arg1, far); QCOMPARE(events.back().request_id, uint64_t(100));
        QCOMPARE(model.applyPage(page(1, far, 2, 2)), UE_STALE_REVISION);
        QCOMPARE(model.firstRow(), uint64_t(0));
        QCOMPARE(model.applyPage(page(1, far, 2)), UE_OK);
        QCOMPARE(model.firstRow(), far); QCOMPARE(model.rowCount(), 100);
        QCOMPARE(model.data(model.index(0, 0), Qt::UserRole).toULongLong(), far);
    }
    /** Preview — байты проекции: мнемоники и блоки xHH, spans по границам Go, где каждый
     * недопустимый байт — отдельная единица. */
    void previewShowsInvalidBytesAsBlobs() {
        uniedit::ResultsModel model([](ue_event) { return UE_OK; });
        uniedit::ResultsState state;
        QCOMPARE(uniedit::decodeResultsState(metadata(5, 1), state), UE_OK);
        QCOMPARE(model.applyState(state), UE_OK);
        const auto text = QByteArray("a\0", 2) + QByteArray::fromHex("eda080e282ac") + "ERROR";
        QCOMPARE(model.applyPage(rowPage(5, text, {{3, 4}, {5, 13}})), UE_OK);
        QCOMPARE(model.data(model.index(0, 2)).toString(), QString::fromUtf8("aNULxEDxA0x80€ERROR"));
        QCOMPARE(model.blobs(model.index(0, 2)), (QList<QPair<int, int>>{{1, 4}, {4, 7}, {7, 10}, {10, 13}}));
        QCOMPARE(model.highlights(model.index(0, 2)), (QList<QPair<int, int>>{{7, 10}, {13, 19}}));
        QCOMPARE(model.applyPage(rowPage(5, text, {{6, 8}})), UE_INVALID);
        QCOMPARE(model.highlights(model.index(0, 2)), (QList<QPair<int, int>>{{7, 10}, {13, 19}}));
        QWidget owner;
        uniedit::ResultsPanel panel([](ue_event) { return UE_OK; }, &owner);
        QCOMPARE(panel.applyState(metadata(6, 1)), UE_OK);
        QCOMPARE(panel.applyPage(rowPage(6, text, {{3, 4}})), UE_OK);
        panel.setFloating(true); panel.resize(900, 300); panel.show();
        QTest::qWait(30);
        QVERIFY(!panel.grab().isNull());
    }
    /** Ни миллион строк, ни перебор страниц не создают массив всего набора. */
    void previewCacheIsBounded() {
        uniedit::ResultsModel model([](ue_event) { return UE_OK; });
        uniedit::ResultsState state;
        QCOMPARE(uniedit::decodeResultsState(metadata(2, 1000000), state), UE_OK);
        QCOMPARE(model.applyState(state), UE_OK);
        for (uint64_t first = 0; first < 4096; first += 128) {
            QCOMPARE(model.applyPage(page(2, first, 128, 1, true)), UE_OK);
            QVERIFY(model.cacheBytes() <= (1 << 20));
        }
        QCOMPARE(model.rowCount(), 4096);
        QCOMPARE(model.data(model.index(4095, 2)).toString().size(), 256);
        auto broken = page(2, 0, 1); broken.chop(1);
        QCOMPARE(model.applyPage(broken), UE_INVALID);
        QCOMPARE(model.data(model.index(4095, 2)).toString().size(), 256);
    }
    /** Три независимых набора переключаются; Repeat отправляет старый ID как
     * источник нового запуска, Close не удаляет вкладку до решения Go. */
    void threeSetsRepeatAndClose() {
        std::vector<ue_event> events;
        QWidget owner;
        uniedit::ResultsPanel panel([&](ue_event event) { events.push_back(event); return UE_OK; }, &owner);
        for (uint64_t id = 1; id <= 3; ++id) {
            QCOMPARE(panel.applyState(metadata(id, 1000000, 1, id == 2 ? 2 : 1)), UE_OK);
            QCOMPARE(panel.applyPage(page(id, 0, 2)), UE_OK);
        }
        auto *tabs = panel.findChild<QTabWidget *>(); QVERIFY(tabs); QCOMPARE(tabs->count(), 3);
        tabs->setCurrentIndex(1);
        owner.resize(1200, 600); owner.show(); panel.setFloating(true); panel.resize(1100, 400); panel.show();
        QTest::qWait(30);
        auto buttons = tabs->currentWidget()->findChildren<QPushButton *>();
        QPushButton *repeat = nullptr;
        for (auto *button : buttons) if (button->text().startsWith(QStringLiteral("Повторить"))) repeat = button;
        QVERIFY(repeat); events.clear(); QTest::mouseClick(repeat, Qt::LeftButton);
        QVERIFY(!events.empty()); QCOMPARE(events.back().arg0, uint64_t(UE_RESULTS_REPEAT));
        QCOMPARE(events.back().document_id, uint64_t(2)); QCOMPARE(tabs->count(), 3);
        auto *table = tabs->currentWidget()->findChild<QTableView *>(); QVERIFY(table);
        auto *match = tabs->currentWidget()->findChild<QLineEdit *>(QStringLiteral("results-match")); QVERIFY(match);
        const uint64_t ordinal = (uint64_t(1)<<54)+7;
        match->setText(QString::number(ordinal+1));
        table->setCurrentIndex(table->model()->index(0,2)); table->setFocus();
        events.clear(); QTest::keyClick(table,Qt::Key_Return);
        QVERIFY(!events.empty()); QCOMPARE(events.back().arg0,uint64_t(UE_RESULTS_NAVIGATE));
        QCOMPARE(events.size(), size_t(1));
        QCOMPARE(events.back().arg1,uint64_t(0)); QCOMPARE(events.back().request_id,ordinal);
        events.clear(); QTest::keyClick(table, Qt::Key_Enter, Qt::KeypadModifier);
        QCOMPARE(events.size(), size_t(1));
        QCOMPARE(events.back().arg0, uint64_t(UE_RESULTS_NAVIGATE));
        QCOMPARE(events.back().request_id, ordinal);
        // Go создаёт следующий запуск в новый ID, не заменяя результат источника.
        QCOMPARE(panel.applyState(metadata(4, 0)), UE_OK); QCOMPARE(tabs->count(), 4);
        QCOMPARE(panel.applyPage(page(2, 0, 2)), UE_OK);
        tabs->setCurrentIndex(1);
        QVERIFY(panel.grab().save(QDir(QCoreApplication::applicationDirPath()).absoluteFilePath(QStringLiteral("../../../reports/results-panel.png"))));
        QCOMPARE(panel.closeSet(2, 2), UE_STALE_HANDLE); QCOMPARE(tabs->count(), 4);
        QCOMPARE(panel.closeSet(2, 1), UE_OK); QCOMPARE(tabs->count(), 3);
        QCOMPARE(panel.applyPage(page(2, 0, 1)), UE_STALE_HANDLE);
    }
    /** C ABI 1.6 действительно маршрутизирует metadata/Close через queued GUI,
     * проверяя identity без native editor handle. */
    void bridgeRoutesResultsCommands() {
        ue_handle app = 0;
        QCOMPARE(ue_app_create(1, &app), UE_OK);
        auto cleanup = qScopeGuard([&] { ue_app_dispose(app); });
        QCOMPARE(ue_app_show(app), UE_OK);
        uint64_t serial = 0;
        auto call = [&](uint32_t kind, uint64_t arg0, uint64_t arg1, const QByteArray &payload) {
            ue_request request{}; request.size = sizeof(request); request.major = 1;
            request.request_id = ++serial; request.kind = kind; request.arg0 = arg0; request.arg1 = arg1;
            if (!payload.isEmpty() && ue_payload_create(reinterpret_cast<const uint8_t *>(payload.constData()), uint64_t(payload.size()), &request.payload_handle) != UE_OK)
                return UE_RESOURCE;
            const auto submitted = ue_submit(app, &request);
            if (request.payload_handle) ue_payload_free(request.payload_handle);
            if (submitted != UE_OK) return submitted;
            for (int i = 0; i < 100; ++i) {
                QCoreApplication::processEvents();
                ue_event event{}; event.size = sizeof(event); event.major = 1;
                if (ue_poll_event(app, &event) == UE_OK && event.kind == UE_EVENT_ACK && event.request_id == serial)
                    return static_cast<ue_status>(event.status);
                QTest::qWait(1);
            }
            return UE_BUSY;
        };
        QCOMPARE(call(UE_CMD_RESULTS_STATE, 0, 0, metadata(99, 0)), UE_OK);
        QCOMPARE(call(UE_CMD_RESULTS_CLOSE, 99, 2, {}), UE_STALE_HANDLE);
        QCOMPARE(call(UE_CMD_RESULTS_CLOSE, 99, 1, {}), UE_OK);
    }
    /** Выбор переносит точные row IDs; backpressure освобождает rejected payload,
     * а весь набор отправляется без массива IDs и без привязки к текущему окну. */
    void exportSelectionAndBackpressure() {
        QWidget owner;
        std::vector<ue_event> events;
        std::vector<ue_handle> rejected;
        int busy = 2;
        uniedit::ResultsPanel panel([&](ue_event event) {
            if (event.arg0 == UE_RESULTS_EXPORT_SELECTED && busy-- > 0) { rejected.push_back(event.payload_handle); return UE_BUSY; }
            events.push_back(event); return UE_OK;
        }, &owner);
        QCOMPARE(panel.applyState(metadata(81, 1000000)), UE_OK);
        auto *table = panel.findChild<QTableView *>(); QVERIFY(table);
        table->selectionModel()->select(table->model()->index(3,0), QItemSelectionModel::Select|QItemSelectionModel::Rows);
        table->selectionModel()->select(table->model()->index(0,0), QItemSelectionModel::Select|QItemSelectionModel::Rows);
        events.clear();
        auto *selected = panel.findChild<QPushButton *>(QStringLiteral("results-export-6")); QVERIFY(selected); selected->click();
        QTRY_VERIFY(std::any_of(events.begin(),events.end(),[](const ue_event &e){return e.arg0==UE_RESULTS_EXPORT_SELECTED;}));
        for (auto handle:rejected) { uint8_t data[16]; uint64_t n=0; QCOMPARE(ue_payload_read(handle,0,data,16,&n),UE_STALE_HANDLE); }
        const auto event=*std::find_if(events.begin(),events.end(),[](const ue_event &e){return e.arg0==UE_RESULTS_EXPORT_SELECTED;});
        uint8_t data[16];uint64_t n=0;
        QCOMPARE(ue_payload_read(event.payload_handle,0,data,16,&n),UE_OK);QCOMPARE(n,uint64_t(16));
        QCOMPARE(qFromLittleEndian<uint64_t>(data),uint64_t(0));QCOMPARE(qFromLittleEndian<uint64_t>(data+8),uint64_t(3));
        QCOMPARE(ue_payload_free(event.payload_handle),UE_OK);
        auto *all=panel.findChild<QPushButton *>(QStringLiteral("results-export-5"));QVERIFY(all);events.clear();all->click();
        QCOMPARE(events.back().arg0,uint64_t(UE_RESULTS_EXPORT_ALL));QCOMPARE(events.back().payload_handle,uint64_t(0));
    }
};
QTEST_MAIN(ResultsTests)
#include "results_test.moc"
