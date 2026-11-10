#include "structure_model.h"
#include <QAbstractItemModelTester>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QTreeView>
#include <QtTest/QTest>
/** Bounded lazy модель и точные uint64 без DOM/файлового I/O. */
class StructureTest final : public QObject {
  Q_OBJECT
private slots:
  /** Qt проверяет parent/index/count инварианты при apply/reset. */
  void modelContracts() {
    uniedit::StructureModel model;
    QAbstractItemModelTester tester(
        &model, QAbstractItemModelTester::FailureReportingMode::QtTest);
    uniedit::StructurePage page;
    page.document = 1;
    page.root = 3;
    page.revision = 2;
    page.generation = 7;
    page.parent = 96;
    page.total = 2;
    page.title = "JSON";
    page.rows = {{uint64_t(1) << 63 | 17, "a", "object", true},
                 {234, "a", "number", false}};
    model.apply(page);
    QCOMPARE(model.rowCount(), 1);
    const auto parent = model.index(0, 0);
    QCOMPARE(model.rowCount(parent), 2);
    QCOMPARE(model.parent(model.index(1, 0, parent)), parent);
    QCOMPARE(model.data(model.index(0, 0, parent), Qt::UserRole).toULongLong(),
             (uint64_t(1) << 63) | 17);
    model.apply({});
    QCOMPARE(model.rowCount(), 0);
  }
  /** Неизвестная/неполная страница оставляет прежнюю готовую модель. */
  void rejectsMalformedPage() {
    uniedit::StructureDock dock([](ue_event) { return UE_OK; }, nullptr);
    QJsonObject p{{"document", "1"},
                  {"root", "3"},
                  {"revision", "2"},
                  {"generation", "7"},
                  {"parent", "96"},
                  {"up", "0"},
                  {"first", "0"},
                  {"total", "1"},
                  {"title", "XML"},
                  {"status", ""},
                  {"rows", QJsonArray{QJsonObject{{"id", "9007199254740999"},
                                                  {"name", "p:a"},
                                                  {"kind", "element"},
                                                  {"children", true}}}}};
    QCOMPARE(dock.apply(QJsonDocument(p).toJson()), UE_OK);
    auto *view = dock.findChild<QTreeView *>("structure-tree");
    QVERIFY(view);
    auto *model = dynamic_cast<uniedit::StructureModel *>(view->model());
    QVERIFY(model);
    p["total"] = "0";
    QCOMPARE(dock.apply(QJsonDocument(p).toJson()), UE_INVALID);
    QCOMPARE(model->page().total, uint64_t(1));
    dock.clear();
    QCOMPARE(model->rowCount(), 0);
  }
};
QTEST_MAIN(StructureTest)
#include "structure_test.moc"
