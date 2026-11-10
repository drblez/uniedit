#include "lex_style_test.h"

/** XML baseline одинаков для Full/Windowed/Browse, включая многолинейный
 * контекст. */
class XMLStylesTest final : public QObject {
  Q_OBJECT
private slots:
  /** CDATA/comment/PI пересекают страницы; styles, fold и lineState
   * сохраняются. */
  void multilineContextAcrossPages() {
    const auto text =
        QByteArray("<?xml version=\"1.0\"?>\r\n<r xmlns:n=\"urn:n\">\n<!-- ") +
        QByteArray(65521, 'x') +
        QByteArray("\nend --><n:x a='x&amp;y'><![CDATA[x < y\r\n& z]]>\n") +
        QString::fromUtf8("текст🙂").toUtf8() +
        QByteArray("</n:x><?pi keep?></r>");
    uniedit::test::checkLexStyleEquivalence(text, UE_LEX_XML);
  }
  /** Cancel/ошибка хранилища явно запрещают публикацию готового цвета. */
  void failuresCannotPublishReady() {
    for (int mode = 0; mode < 2; ++mode) {
      const auto text = QByteArray("<r a='value'>text</r>\n").repeated(100);
      uniedit::test::DiskIO io(text);
      uniedit::lex::PagedDocument paged(io, uint64_t(text.size()), 256 * 1024,
                                        17);
      if (mode == 0)
        io.cancelAfter = io.reads + 5;
      else
        io.failWrite = true;
      QCOMPARE(uniedit::lex::runLexer(UE_LEX_XML, paged),
               mode == 0 ? UE_LEX_CANCELLED : UE_LEX_IO);
    }
  }
};
QTEST_MAIN(XMLStylesTest)
#include "xml_styles_test.moc"
