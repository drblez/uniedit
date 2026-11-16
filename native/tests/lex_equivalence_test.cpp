#include "ScintillaEditBase.h"
#include "paged_document.h"
#include <QFile>
#include <QTemporaryDir>
#include <QtTest/QTest>
#include <array>
#include <forward_list>
#include <map>
#include <memory>
// Document эталонной Scintilla нужен как IDocument для сверки символов и позиций.
#include "ILoader.h"
#include "CharacterCategoryMap.h"
#include "Position.h"
#include "SplitVector.h"
#include "Partitioning.h"
#include "RunStyles.h"
#include "CellBuffer.h"
#include "PerLine.h"
#include "CharClassify.h"
#include "Decoration.h"
#include "CaseFolder.h"
#include "Document.h"

#include "lex_style_test.h"
using uniedit::test::DiskIO;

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
    QTest::newRow("json-utf8")
        << QString::fromUtf8("{\"ключ\":\"я😀\",\"null\":null}\n").toUtf8()
        << int(UE_LEX_JSON);
    QTest::newRow("json-unfinished")
        << QByteArray("{\"key\": [1, 2,\n\"partial\\") << int(UE_LEX_JSON);
    QTest::newRow("xml-cdata-crlf")
        << QByteArray("<?xml version=\"1.0\"?>\r\n<r xmlns:n=\"u\"><!-- split "
                      "comment --><n:x "
                      "a=\"x&amp;y\"><![CDATA[x < y\r\n & z]]></n:x></r>\r\n")
        << int(UE_LEX_XML);
    QTest::newRow("xml-disabled-languages")
        << QByteArray("<r><?php echo 'private'; ?><script>var x = "
                      "1;</script>{% include 'file' %}<x a='v'/></r>")
        << int(UE_LEX_XML);
    QTest::newRow("xml-standalone-cr")
        << QByteArray("<r>\r<x/>\r\n<y>z</y>\n</r>") << int(UE_LEX_XML);
    QTest::newRow("cpp") << QByteArray("int main() { /* comment */ return 42; }\n") << int(UE_LEX_CPP);
    QTest::newRow("go") << QByteArray("package main\n// comment\nfunc main() { println(`text`) }\n") << int(UE_LEX_GO);
    QTest::newRow("python") << QByteArray("# comment\ndef greet():\n    return \"text\"\n") << int(UE_LEX_PYTHON);
    QTest::newRow("javascript") << QByteArray("// comment\nconst text = `hello`;\n") << int(UE_LEX_JAVASCRIPT);
    QTest::newRow("sql") << QByteArray("-- comment\nSELECT name FROM users WHERE id = 42;\n") << int(UE_LEX_SQL);
    QTest::newRow("shell") << QByteArray("#!/bin/sh\nif true; then echo \"$HOME\"; fi\n") << int(UE_LEX_SHELL);
    QTest::newRow("html") << QByteArray("<html><body class=\"x\">text</body></html>\n") << int(UE_LEX_HTML);
    QTest::newRow("css") << QByteArray("/* comment */\nbody { color: \"red\"; }\n") << int(UE_LEX_CSS);
    QTest::newRow("yaml") << QByteArray("# comment\nname: true\n") << int(UE_LEX_YAML);
    QTest::newRow("markdown") << QByteArray("# Title\n**bold** and `code`\n") << int(UE_LEX_MARKDOWN);
    QTest::newRow("ini") << QByteArray("; comment\n[section]\nkey=value\n") << int(UE_LEX_INI);
    QTest::newRow("makefile") << QByteArray("# comment\nall: target\n\techo $(VALUE)\n") << int(UE_LEX_MAKEFILE);
    QTest::newRow("diff") << QByteArray("--- old\n+++ new\n@@ -1 +1 @@\n-old\n+new\n") << int(UE_LEX_DIFF);
    QTest::newRow("rust") << QByteArray("// comment\nfn main() { let x = \"text\"; }\n") << int(UE_LEX_RUST);
    QTest::newRow("java") << QByteArray("// comment\npublic class Main { int value = 42; }\n") << int(UE_LEX_JAVA);
    QTest::newRow("csharp") << QByteArray("// comment\npublic class Main { string value = \"text\"; }\n") << int(UE_LEX_CSHARP);
    QTest::newRow("empty") << QByteArray("") << int(UE_LEX_JSON);
    QTest::newRow("invalid-surrogate-triple")
        << QByteArray::fromHex("eda080") << int(UE_LEX_JSON);
    QTest::newRow("invalid-truncated") << QByteArray::fromHex("f09f") << int(UE_LEX_JSON);
    QTest::newRow("invalid-ff") << QByteArray::fromHex("ff") << int(UE_LEX_JSON);
    QTest::newRow("noncharacter") << QByteArray::fromHex("efbfbe") << int(UE_LEX_JSON);
    QTest::newRow("json-string-with-triple")
        << QByteArray("{\"key\": \"a") + QByteArray::fromHex("eda080") +
               QByteArray("b\", \"odd\": \"") + QByteArray::fromHex("e08181ff") +
               QByteArray("\",\r\n\"n\": 1}\n")
        << int(UE_LEX_JSON);
    QTest::newRow("xml-invalid-bytes")
        << QByteArray("<r a=\"") + QByteArray::fromHex("ff80") + QByteArray("\"><x>") +
               QByteArray::fromHex("eda080f09f") + QByteArray("</x></r>\n")
        << int(UE_LEX_XML);
  }
  void fullAndPaged() {
    QFETCH(QByteArray, text);
    QFETCH(int, language);
    uniedit::test::checkLexStyleEquivalence(text, language);
  }

  void bufferPointerAndUnsupportedDecorationsAreRefused() {
    DiskIO io("{}");
    uniedit::lex::PagedDocument paged(io, 2);
    QCOMPARE(paged.BufferPointer(), nullptr);
    QCOMPARE(paged.status(), UE_LEX_NEEDS_CONTIGUOUS);
    QCOMPARE(uniedit::lex::runLexer(UE_LEX_JSON, paged),
             UE_LEX_NEEDS_CONTIGUOUS);
    DiskIO second("{}");
    uniedit::lex::PagedDocument unsupported(second, 2);
    QVERIFY_THROWS_EXCEPTION(uniedit::lex::Failure,
                             unsupported.DecorationFillRange(0, 1, 1));
    QCOMPARE(unsupported.status(), UE_LEX_UNSUPPORTED);
  }
  /** Символы, ширины и относительные позиции у недопустимых байтов совпадают с
   * Document эталонной Scintilla, включая несимволы и неполный конец текста. */
  void invalidBytesMatchScintillaDocument() {
    const auto text =
        QByteArray("a") + QString::fromUtf8("я😀").toUtf8() +
        QByteArray::fromHex("eda080" "e080" "f09f" "78" "efbfbe" "efb790"
                            "f4908080" "f48fbfbf" "c0af" "80" "bf" "f8") +
        QByteArray("\r\n") + QByteArray::fromHex("e282ac" "f09f98");
    ScintillaEditBase reference;
    reference.send(SCI_SETCODEPAGE, SC_CP_UTF8);
    reference.sends(SCI_ADDTEXT, text.size(), text.constData());
    // SCI_GETDOCPOINTER возвращает IDocumentEditable (Editor.cxx:8441-8442).
    Scintilla::IDocument *expected = static_cast<Scintilla::Internal::Document *>(
        reinterpret_cast<Scintilla::IDocumentEditable *>(reference.send(SCI_GETDOCPOINTER)));
    DiskIO io(text);
    uniedit::lex::PagedDocument paged(io, uint64_t(text.size()), 256 * 1024, 7);
    for (Sci_Position position = 0; position < text.size(); ++position) {
      Sci_Position width = 0, expectedWidth = 0;
      QCOMPARE(paged.GetCharacterAndWidth(position, &width),
               expected->GetCharacterAndWidth(position, &expectedWidth));
      QCOMPARE(width, expectedWidth);
    }
    for (Sci_Position position = 0; position <= text.size(); ++position)
      for (const Sci_Position offset : {-3, -2, -1, 1, 2, 3})
        QCOMPARE(paged.GetRelativePosition(position, offset),
                 expected->GetRelativePosition(position, offset));
    QCOMPARE(paged.status(), UE_LEX_OK);
    QCOMPARE(paged.GetCharacterAndWidth(1, nullptr), 0x44f);
    Sci_Position width = 0;
    QCOMPARE(paged.GetCharacterAndWidth(7, &width), 0xdc80 + 0xed);
    QCOMPARE(width, Sci_Position(1));
  }
  void unicodeCoordinatesAndPreviousLineValuesMatchScintilla() {
    const auto text = QString::fromUtf8("a😀я\r\nb").toUtf8();
    DiskIO io(text);
    uniedit::lex::PagedDocument document(io, uint64_t(text.size()), 256 * 1024,
                                         7);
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
      uint64_t read(uint32_t stream, uint64_t offset, uint8_t *out,
                    uint32_t bytes) override {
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
      uniedit::lex::PagedDocument paged(io, uint64_t(text.size()), 256 * 1024,
                                        17);
      if (mode == 0)
        io.cancelAfter = io.reads + 5;
      else if (mode == 1)
        io.stale = true;
      else
        io.failWrite = true;
      const auto status = uniedit::lex::runLexer(UE_LEX_JSON, paged);
      QCOMPARE(status, mode == 0   ? UE_LEX_CANCELLED
                       : mode == 1 ? UE_LEX_STALE
                                   : UE_LEX_IO);
    }
  }
};
QTEST_MAIN(LexEquivalenceTest)
#include "lex_equivalence_test.moc"
