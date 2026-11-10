#include "main_window.h"
#include <QAction>
#include <QJsonDocument>
#include <QJsonObject>
#include <QtTest/QTest>

/** Профиль меняет только UI и отвергает весь конфликтующий набор. */
class ProfilesTest final : public QObject {
  Q_OBJECT
private slots:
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
};
QTEST_MAIN(ProfilesTest)
#include "profiles_test.moc"
