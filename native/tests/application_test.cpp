#include "bridge.h"
#include <QApplication>
#include <QProcess>
#include <QTimer>
#include <QWidget>
#include <QtTest/QTest>
#include <future>
#include <stdexcept>

class ThrowingObject final : public QObject {
    bool resource_;

  public:
    explicit ThrowingObject(bool resource) : resource_(resource) {}
    bool event(QEvent *event) override {
        if (event->type() == QEvent::User) {
            if (resource_)
                throw std::bad_alloc();
            throw std::runtime_error("private text must never escape");
        }
        return QObject::event(event);
    }
};
class ApplicationTest final : public QObject {
    Q_OBJECT
  private slots:
    void showAndCloseUseQueuedApplicationAction() {
        ue_handle app = 0;
        QCOMPARE(ue_app_create(1, &app), UE_OK);
        QCOMPARE(ue_app_show(app), UE_OK);
        QWidget *shell = nullptr;
        for (auto *widget : QApplication::topLevelWidgets())
            if (widget->objectName() == QStringLiteral("uniedit-main-window"))
                shell = widget;
        QVERIFY(shell);
        shell->close();
        ue_event event{};
        event.size = sizeof(event);
        event.major = 1;
        QCOMPARE(ue_poll_event(app, &event), UE_OK);
        QCOMPARE(event.kind, uint32_t(UE_EVENT_ACTION));
        QCOMPARE(event.arg0, uint64_t(UE_ACTION_CLOSE));
        QCOMPARE(event.document_id, uint64_t(0));
        auto result = std::async(std::launch::async, [&] { return ue_app_show(app); });
        QCOMPARE(result.get(), UE_WRONG_THREAD);
        QCOMPARE(ue_app_dispose(app), UE_OK);
    }
    void ownsLifecycleAndGuardsEventExceptions_data() {
        QTest::addColumn<QString>("mode");
        QTest::newRow("lifecycle") << QStringLiteral("--lifecycle");
        QTest::newRow("exception") << QStringLiteral("--exception");
        QTest::newRow("resource") << QStringLiteral("--resource");
    }
    void ownsLifecycleAndGuardsEventExceptions() {
        QFETCH(QString, mode);
        QProcess child;
        child.start(QCoreApplication::applicationFilePath(), {mode});
        QVERIFY(child.waitForFinished(5000));
        QCOMPARE(child.exitStatus(), QProcess::NormalExit);
        QCOMPARE(child.exitCode(), 0);
        QVERIFY(!child.readAllStandardError().contains("private text"));
    }
};
int main(int argc, char **argv) {
    if (argc > 1 && QByteArray(argv[1]).startsWith("--")) {
        const QByteArray mode(argv[1]);
        ue_handle handle = 0;
        if (ue_app_create(1, &handle) != UE_OK || ue_app_show(handle) != UE_OK)
            return 2;
        bool disposeBusy = false;
        ThrowingObject object(mode == "--resource");
        QTimer::singleShot(0, [&] {
            disposeBusy = ue_app_dispose(handle) == UE_BUSY;
            if (mode == "--lifecycle")
                ue_app_quit(handle);
            else
                QCoreApplication::postEvent(&object, new QEvent(QEvent::User));
        });
        int32_t code = -1;
        const auto status = ue_app_exec(handle, &code);
        if (!disposeBusy)
            return 3;
        if (mode == "--lifecycle"
                ? (status != UE_OK || code != 0)
                : (status != (mode == "--resource" ? UE_RESOURCE : UE_EXCEPTION) || code != 70))
            return 4;
        return ue_app_dispose(handle) == UE_OK ? 0 : 5;
    }
    QApplication application(argc, argv);
    ApplicationTest test;
    return QTest::qExec(&test, argc, argv);
}
#include "application_test.moc"
