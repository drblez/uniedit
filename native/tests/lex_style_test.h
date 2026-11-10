#ifndef UNIEDIT_LEX_STYLE_TEST_H
#define UNIEDIT_LEX_STYLE_TEST_H
#include "ScintillaEditBase.h"
#include "paged_document.h"
#include <QFile>
#include <QTemporaryDir>
#include <QtTest/QTest>
#include <array>
#include <memory>

namespace uniedit::test {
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
      files_[index] = std::make_unique<QFile>(directory_.path() +
                                              QStringLiteral("/%1").arg(index));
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
  uint64_t read(uint32_t stream, uint64_t offset, uint8_t *out,
                uint32_t bytes) override {
    check();
    ++reads;
    maxRead = std::max(maxRead, uint64_t(bytes));
    if (stream >= files_.size() || !files_[stream]->seek(qint64(offset)))
      throw uniedit::lex::Failure(UE_LEX_IO);
    const auto count =
        files_[stream]->read(reinterpret_cast<char *>(out), bytes);
    if (count < 0)
      throw uniedit::lex::Failure(UE_LEX_IO);
    return uint64_t(count);
  }
  void write(uint32_t stream, uint64_t offset, const uint8_t *data,
             uint32_t bytes) override {
    check();
    maxWrite = std::max(maxWrite, uint64_t(bytes));
    if (failWrite || stream == 0 || stream >= files_.size() ||
        !files_[stream]->seek(qint64(offset)) ||
        files_[stream]->write(reinterpret_cast<const char *>(data), bytes) !=
            bytes)
      throw uniedit::lex::Failure(UE_LEX_IO);
  }
  QByteArray contents(uint32_t stream) {
    files_[stream]->seek(0);
    return files_[stream]->readAll();
  }
};
} // namespace uniedit::test

namespace uniedit::test {
/** Сверяет styles/lineState/folds всех страниц с полным штатным lexer.
 * text — синтетический UTF-8; language — UE_LEX_JSON/XML. Qt Test фиксирует
 * каждое несовпадение, PagedDocument не держит полный текст/DOM в памяти.
 */
inline void checkLexStyleEquivalence(const QByteArray &text, int language) {
  ScintillaEditBase reference;
  reference.send(SCI_SETCODEPAGE, SC_CP_UTF8);
  reference.send(SCI_SETUNDOCOLLECTION, false);
  reference.sends(SCI_ADDTEXT, text.size(), text.constData());
  reference.send(SCI_SETILEXER, 0,
                 reinterpret_cast<sptr_t>(
                     uniedit::lex::configuredLexer(uint32_t(language))));
  reference.send(SCI_COLOURISE, 0, -1);
  for (const uint32_t pageBytes : {7, 17, 65536}) {
    DiskIO io(text);
    const uint64_t budget = 128 * 1024 + 8 * (uint64_t(pageBytes) + 512);
    uniedit::lex::PagedDocument paged(io, uint64_t(text.size()), budget,
                                      pageBytes);
    QCOMPARE(uniedit::lex::runLexer(uint32_t(language), paged), UE_LEX_OK);
    const auto styles = io.contents(UE_LEX_STYLES);
    QCOMPARE(styles.size(), text.size());
    for (qsizetype index = 0; index < text.size(); ++index)
      QCOMPARE(uint8_t(styles[index]),
               uint8_t(reference.send(SCI_GETSTYLEAT, uptr_t(index))));
    const auto lines = reference.send(SCI_GETLINECOUNT);
    QCOMPARE(paged.lineCount(), uint64_t(lines));
    for (sptr_t line = 0; line < lines; ++line) {
      QCOMPARE(paged.GetLineState(line),
               int(reference.send(SCI_GETLINESTATE, uptr_t(line))));
      QCOMPARE(paged.GetLevel(line),
               int(reference.send(SCI_GETFOLDLEVEL, uptr_t(line))));
      QCOMPARE(paged.LineStart(line), Sci_Position(reference.send(
                                          SCI_POSITIONFROMLINE, uptr_t(line))));
      QCOMPARE(paged.LineEnd(line), Sci_Position(reference.send(
                                        SCI_GETLINEENDPOSITION, uptr_t(line))));
    }
    QVERIFY(paged.stats().peakBytes <= budget);
    QVERIFY(io.maxRead <= pageBytes);
    QVERIFY(io.maxWrite <= pageBytes);
  }
}
} // namespace uniedit::test
#endif
