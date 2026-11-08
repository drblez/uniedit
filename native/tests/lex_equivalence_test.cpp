#include "ScintillaEditBase.h"
#include "paged_document.h"
#include <QFile>
#include <QTemporaryDir>
#include <QtTest/QTest>
#include <array>
#include <memory>

namespace {
class DiskIO final : public uniedit::lex::PagedIO {
    QTemporaryDir directory_;
    std::array<std::unique_ptr<QFile>, 5> files_;

  public:
    uint64_t maxRead = 0, maxWrite = 0, reads = 0;
    uint64_t cancelAfter = 0;
    bool stale = false, failWrite = false;
    explicit DiskIO(const QByteArray &source) {
        if (!directory_.isValid())
            qFatal("temp dir");
        for (size_t index = 0; index < files_.size(); ++index) {
            files_[index] = std::make_unique<QFile>(directory_.path() + QStringLiteral("/%1").arg(index));
            if (!files_[index]->open(QIODevice::ReadWrite))
                qFatal("file open");
        }
        if (files_[0]->write(source) != source.size())
            qFatal("source write");
    }
    void check() override {
        if (stale)
            throw uniedit::lex::Failure(UE_LEX_STALE);
        if (cancelAfter && reads >= cancelAfter)
            throw uniedit::lex::Failure(UE_LEX_CANCELLED);
    }
    uint64_t read(uint32_t stream, uint64_t offset, uint8_t *out, uint32_t bytes) override {
        check();
        ++reads;
        maxRead = std::max(maxRead, uint64_t(bytes));
        if (stream >= files_.size() || !files_[stream]->seek(qint64(offset)))
            throw uniedit::lex::Failure(UE_LEX_IO);
        const auto count = files_[stream]->read(reinterpret_cast<char *>(out), bytes);
        if (count < 0)
            throw uniedit::lex::Failure(UE_LEX_IO);
        return uint64_t(count);
    }
    void write(uint32_t stream, uint64_t offset, const uint8_t *data, uint32_t bytes) override {
        check();
        maxWrite = std::max(maxWrite, uint64_t(bytes));
        if (failWrite || stream == 0 || stream >= files_.size() || !files_[stream]->seek(qint64(offset)) ||
            files_[stream]->write(reinterpret_cast<const char *>(data), bytes) != bytes)
            throw uniedit::lex::Failure(UE_LEX_IO);
    }
    QByteArray contents(uint32_t stream) {
        files_[stream]->seek(0);
        return files_[stream]->readAll();
    }
};
} // namespace

class LexEquivalenceTest final : public QObject {
    Q_OBJECT
  private slots:
    void fullAndPaged_data() {
        QTest::addColumn<QByteArray>("text");
        QTest::addColumn<int>("language");
        QTest::newRow("json-escape-crlf")
            << QByteArray("{\r\n \"key\": \"escape \\\" and \\uD83D\\uDE00\", "
                          "\"url\":\"https://a/b\",\"n\":1.2e-3,\"ok\":true}\r\n")
            << int(UE_LEX_JSON);
        QTest::newRow("json-utf8") << QString::fromUtf8("{\"ключ\":\"я😀\",\"null\":null}\n").toUtf8()
                                   << int(UE_LEX_JSON);
        QTest::newRow("json-unfinished") << QByteArray("{\"key\": [1, 2,\n\"partial\\") << int(UE_LEX_JSON);
        QTest::newRow("xml-cdata-crlf")
            << QByteArray("<?xml version=\"1.0\"?>\r\n<r xmlns:n=\"u\"><!-- split comment --><n:x "
                          "a=\"x&amp;y\"><![CDATA[x < y\r\n & z]]></n:x></r>\r\n")
            << int(UE_LEX_XML);
        QTest::newRow("xml-disabled-languages")
            << QByteArray(
                   "<r><?php echo 'private'; ?><script>var x = 1;</script>{% include 'file' %}<x a='v'/></r>")
            << int(UE_LEX_XML);
        QTest::newRow("xml-standalone-cr") << QByteArray("<r>\r<x/>\r\n<y>z</y>\n</r>") << int(UE_LEX_XML);
        QTest::newRow("empty") << QByteArray("") << int(UE_LEX_JSON);
    }
    void fullAndPaged() {
        QFETCH(QByteArray, text);
        QFETCH(int, language);
        ScintillaEditBase reference;
        reference.send(SCI_SETCODEPAGE, SC_CP_UTF8);
        reference.send(SCI_SETUNDOCOLLECTION, false);
        reference.sends(SCI_ADDTEXT, text.size(), text.constData());
        reference.send(SCI_SETILEXER, 0,
                       reinterpret_cast<sptr_t>(uniedit::lex::configuredLexer(uint32_t(language))));
        reference.send(SCI_COLOURISE, 0, -1);
        for (const uint32_t pageBytes : {7, 17, 65536}) {
            DiskIO io(text);
            const uint64_t budget = 128 * 1024 + 8 * (uint64_t(pageBytes) + 512);
            uniedit::lex::PagedDocument paged(io, uint64_t(text.size()), budget, pageBytes);
            QCOMPARE(uniedit::lex::runLexer(uint32_t(language), paged), UE_LEX_OK);
            const auto styles = io.contents(UE_LEX_STYLES);
            QCOMPARE(styles.size(), text.size());
            for (qsizetype index = 0; index < text.size(); ++index)
                QCOMPARE(uint8_t(styles[index]), uint8_t(reference.send(SCI_GETSTYLEAT, uptr_t(index))));
            const auto lines = reference.send(SCI_GETLINECOUNT);
            QCOMPARE(paged.lineCount(), uint64_t(lines));
            for (sptr_t line = 0; line < lines; ++line) {
                QCOMPARE(paged.GetLineState(line), int(reference.send(SCI_GETLINESTATE, uptr_t(line))));
                QCOMPARE(paged.GetLevel(line), int(reference.send(SCI_GETFOLDLEVEL, uptr_t(line))));
                QCOMPARE(paged.LineStart(line),
                         Sci_Position(reference.send(SCI_POSITIONFROMLINE, uptr_t(line))));
                QCOMPARE(paged.LineEnd(line),
                         Sci_Position(reference.send(SCI_GETLINEENDPOSITION, uptr_t(line))));
            }
            QVERIFY(paged.stats().peakBytes <= budget);
            QVERIFY(io.maxRead <= pageBytes);
            QVERIFY(io.maxWrite <= pageBytes);
        }
    }
    void bufferPointerAndUnsupportedDecorationsAreRefused() {
        DiskIO io("{}");
        uniedit::lex::PagedDocument paged(io, 2);
        QCOMPARE(paged.BufferPointer(), nullptr);
        QCOMPARE(paged.status(), UE_LEX_NEEDS_CONTIGUOUS);
        QCOMPARE(uniedit::lex::runLexer(UE_LEX_JSON, paged), UE_LEX_NEEDS_CONTIGUOUS);
        DiskIO second("{}");
        uniedit::lex::PagedDocument unsupported(second, 2);
        QVERIFY_THROWS_EXCEPTION(uniedit::lex::Failure, unsupported.DecorationSetCurrentIndicator(0));
        QCOMPARE(unsupported.status(), UE_LEX_UNSUPPORTED);
    }
    void malformedUTF8CannotPublishStyles() {
        for (const auto &text :
             {QByteArray::fromHex("eda080"), QByteArray::fromHex("f09f"), QByteArray::fromHex("ff")}) {
            DiskIO io(text);
            uniedit::lex::PagedDocument paged(io, uint64_t(text.size()));
            QCOMPARE(uniedit::lex::runLexer(UE_LEX_JSON, paged), UE_LEX_INVALID);
        }
    }
    void unicodeCoordinatesAndPreviousLineValuesMatchScintilla() {
        const auto text = QString::fromUtf8("a😀я\r\nb").toUtf8();
        DiskIO io(text);
        uniedit::lex::PagedDocument document(io, uint64_t(text.size()), 256 * 1024, 7);
        Sci_Position width = 0;
        QCOMPARE(document.GetCharacterAndWidth(1, &width), 0x1f600);
        QCOMPARE(width, Sci_Position(4));
        QCOMPARE(document.GetRelativePosition(1, 2), Sci_Position(7));
        QCOMPARE(document.GetRelativePosition(7, -2), Sci_Position(1));
        QCOMPARE(document.LineFromPosition(8), Sci_Position(0));
        QCOMPARE(document.LineFromPosition(9), Sci_Position(1));
        QCOMPARE(document.SetLevel(0, 0x401), 0x400);
        QCOMPARE(document.SetLevel(0, 0x402), 0x401);
        QCOMPARE(document.SetLineState(0, 5), 0);
        QCOMPARE(document.SetLineState(0, 6), 5);
    }
    void oneTebibyteLogicalSourceDoesNotRequirePreIndexOrFullBuffer() {
        class SparseIO final : public uniedit::lex::PagedIO {
          public:
            uint64_t sourceCalls = 0, sourceBytes = 0;
            void check() override {}
            uint64_t read(uint32_t stream, uint64_t offset, uint8_t *out, uint32_t bytes) override {
                if (stream != UE_LEX_SOURCE)
                    return 0;
                ++sourceCalls;
                sourceBytes += bytes;
                for (uint32_t index = 0; index < bytes; ++index)
                    out[index] = uint8_t((offset + index) % 251);
                return bytes;
            }
            void write(uint32_t, uint64_t, const uint8_t *, uint32_t) override {
                throw uniedit::lex::Failure(UE_LEX_UNSUPPORTED);
            }
        } io;
        constexpr uint64_t length = uint64_t(1) << 40;
        uniedit::lex::PagedDocument document(io, length);
        QCOMPARE(io.sourceCalls, uint64_t(0));
        char bytes[8]{};
        document.GetCharRange(bytes, Sci_Position(length - 8), sizeof(bytes));
        QCOMPARE(io.sourceCalls, uint64_t(1));
        QVERIFY(io.sourceBytes <= 65536);
        QCOMPARE(uint8_t(bytes[0]), uint8_t((length - 8) % 251));
        QVERIFY(document.stats().peakBytes <= 32 * 1024 * 1024);
    }
    void cancelledStaleAndStorageFailureNeverSucceed() {
        for (int mode = 0; mode < 3; ++mode) {
            const auto text = QByteArray("{\"key\":\"value\"}\n").repeated(100);
            DiskIO io(text);
            uniedit::lex::PagedDocument paged(io, uint64_t(text.size()), 256 * 1024, 17);
            if (mode == 0)
                io.cancelAfter = io.reads + 5;
            else if (mode == 1)
                io.stale = true;
            else
                io.failWrite = true;
            const auto status = uniedit::lex::runLexer(UE_LEX_JSON, paged);
            QCOMPARE(status, mode == 0 ? UE_LEX_CANCELLED : mode == 1 ? UE_LEX_STALE : UE_LEX_IO);
        }
    }
};
QTEST_MAIN(LexEquivalenceTest)
#include "lex_equivalence_test.moc"
