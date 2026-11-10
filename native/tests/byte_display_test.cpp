#include "byte_display.h"
#include <QtTest/QTest>

/** Экранный текст Browse и панели результатов: мнемоники и блоки xHH как в Scintilla,
 * единицы и границы — по правилам Go utf8.DecodeRune. */
class ByteDisplayTest final : public QObject {
    Q_OBJECT
  private slots:
    /** Корректные символы остаются как есть, управляющие получают мнемоники Scintilla. */
    void controlCharactersUseScintillaMnemonics() {
        const auto bytes = QByteArray("a") + QString::fromUtf8("я😀").toUtf8() +
                           QByteArray("\t\x00\x1b\x7f", 4) + QByteArray::fromHex("c280c29f") +
                           QByteArray::fromHex("e280a8e280a9") + "\n\r";
        const auto shown = uniedit::displayBytes(bytes);
        QCOMPARE(shown.text, QString::fromUtf8("aя😀\tNULESCDELPADAPCLSPSLFCR"));
        QCOMPARE(shown.blobs, (QList<QPair<int, int>>{{5, 8}, {8, 11}, {11, 14}, {14, 17}, {17, 20},
                                                       {20, 22}, {22, 24}, {24, 26}, {26, 28}}));
        QCOMPARE(shown.utf16, (std::vector<int>{0, 1, -1, 2, -1, -1, -1, 4, 5, 8, 11, 14, -1, 17,
                                                -1, 20, -1, -1, 22, -1, -1, 24, 26, 28}));
    }
    void invalidBytesAreSeparateBlobs_data() {
        QTest::addColumn<QByteArray>("bytes");
        QTest::addColumn<QString>("text");
        QTest::addColumn<int>("blobs");
        QTest::newRow("ff") << QByteArray::fromHex("ff") << QStringLiteral("xFF") << 1;
        QTest::newRow("surrogate") << QByteArray::fromHex("eda080") << QStringLiteral("xEDxA0x80") << 3;
        QTest::newRow("truncated") << QByteArray::fromHex("f09f") << QStringLiteral("xF0x9F") << 2;
        QTest::newRow("truncated-before-ascii")
            << QByteArray::fromHex("e28261") << QStringLiteral("xE2x82a") << 2;
        QTest::newRow("overlong-2") << QByteArray::fromHex("c0af") << QStringLiteral("xC0xAF") << 2;
        QTest::newRow("overlong-3") << QByteArray::fromHex("e08080") << QStringLiteral("xE0x80x80") << 3;
        QTest::newRow("utf16-odd-byte") << QByteArray::fromHex("e08181") << QStringLiteral("xE0x81x81") << 3;
        QTest::newRow("above-10ffff")
            << QByteArray::fromHex("f4908080") << QStringLiteral("xF4x90x80x80") << 4;
        QTest::newRow("f5") << QByteArray::fromHex("f5") << QStringLiteral("xF5") << 1;
        QTest::newRow("continuations") << QByteArray::fromHex("8080") << QStringLiteral("x80x80") << 2;
        // Go, в отличие от UTF8Classify Scintilla, считает несимволы корректными.
        QTest::newRow("noncharacter") << QByteArray::fromHex("efbfbe") << QString(QChar(0xfffe)) << 0;
        QTest::newRow("e0-low") << QByteArray::fromHex("e0a080") << QString(QChar(0x800)) << 0;
        QTest::newRow("ed-high") << QByteArray::fromHex("ed9fbf") << QString(QChar(0xd7ff)) << 0;
        QTest::newRow("last-scalar")
            << QByteArray::fromHex("f48fbfbf") << QString::fromUcs4(U"\U0010FFFF", 1) << 0;
    }
    void invalidBytesAreSeparateBlobs() {
        QFETCH(QByteArray, bytes);
        QFETCH(QString, text);
        QFETCH(int, blobs);
        const auto shown = uniedit::displayBytes(bytes);
        QCOMPARE(shown.text, text);
        QCOMPARE(int(shown.blobs.size()), blobs);
        QCOMPARE(shown.utf16.size(), size_t(bytes.size()) + 1);
        for (int at = 0; at <= bytes.size(); ++at)
            QCOMPARE(shown.utf16[size_t(at)] >= 0, uniedit::unitStart(bytes, at) == at);
        for (int index = 0; index < blobs; ++index)
            QCOMPARE(shown.blobs[index], (QPair<int, int>{3 * index, 3 * index + 3}));
    }
    /** unitStart отступает к началу корректной последовательности и не дальше трёх байтов. */
    void unitStartFollowsGoBoundaries() {
        const auto bytes = QByteArray("a") + QByteArray::fromHex("d18f" "eda080" "e282ac" "8080808080"
                                                                 "f09f9880" "e282");
        const std::vector<int> starts{0, 1, 1, 3, 4, 5, 6, 6, 6, 9, 10, 11,
                                      12, 13, 14, 14, 14, 14, 18, 19, 20};
        QCOMPARE(size_t(bytes.size()) + 1, starts.size());
        const auto shown = uniedit::displayBytes(bytes);
        for (int at = 0; at <= bytes.size(); ++at) {
            QCOMPARE(uniedit::unitStart(bytes, at), starts[size_t(at)]);
            QCOMPARE(shown.utf16[size_t(at)] >= 0, starts[size_t(at)] == at);
        }
    }
    /** Корректный текст без управляющих символов совпадает с декодером Qt. */
    void validTextMatchesQtDecoder() {
        const auto bytes = QString::fromUtf8("Привет, мир! 你好 🙂  é").toUtf8();
        const auto shown = uniedit::displayBytes(bytes);
        QCOMPARE(shown.text, QString::fromUtf8(bytes));
        QVERIFY(shown.blobs.isEmpty());
    }
    /** Длинная серия байтов продолжения разбирается линейно, каждый байт — граница. */
    void longContinuationRunIsLinear() {
        const QByteArray bytes(100 * 1024, char(0x80));
        const auto shown = uniedit::displayBytes(bytes);
        QCOMPARE(shown.text.size(), qsizetype(3 * bytes.size()));
        QCOMPARE(shown.blobs.size(), bytes.size());
        QCOMPARE(uniedit::unitStart(bytes, 50000), 50000);
        QCOMPARE(shown.utf16[50000], 150000);
    }
};
QTEST_MAIN(ByteDisplayTest)
#include "byte_display_test.moc"
