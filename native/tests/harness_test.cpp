// Проверка инфраструктуры Qt Test, очереди событий и выбранного Core5Compat.
#include <QCoreApplication>
#include <QThread>
#include <QTimer>
#include <QtCore5Compat/QTextCodec>
#include <QtTest/QSignalSpy>
#include <QtTest/QTest>

class HarnessTest final : public QObject {
    Q_OBJECT

  signals:
    void delivered(int value);

  private slots:
    void queuedEventIsObserved() {
        QSignalSpy spy(this, &HarnessTest::delivered);
        QVERIFY(spy.isValid());
        QTimer::singleShot(0, this, [this] {
            QCOMPARE(QThread::currentThread(), QCoreApplication::instance()->thread());
            emit delivered(42);
        });
        QVERIFY(spy.wait(1000));
        QCOMPARE(spy.count(), 1);
        QCOMPARE(spy.takeFirst().at(0).toInt(), 42);
    }

    void core5CompatCodecIsAvailable() {
        auto *codec = QTextCodec::codecForName("Windows-1251");
        QVERIFY(codec != nullptr);
        const QByteArray encoded = QByteArray::fromHex("cff0e8e2e5f2");
        const QString decoded = QString::fromUtf8("Привет");
        QCOMPARE(codec->toUnicode(encoded), decoded);
        QCOMPARE(codec->fromUnicode(decoded), encoded);
    }
};

QTEST_MAIN(HarnessTest)
#include "harness_test.moc"
