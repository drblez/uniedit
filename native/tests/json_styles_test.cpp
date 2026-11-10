#include "lex_style_test.h"

/** Проверяет JSON styles/fold/lineState на швах общего Full/Windowed/Browse
 * lexer. */
class JSONStylesTest final : public QObject {
  Q_OBJECT
private slots:
  /** Escape, Unicode и скобки по обе стороны страницы не теряют контекст. */
  void escapesDuplicatesAndPageContext() {
    const auto text = QByteArray("{\r\n\"a\":\"") + QByteArray(65523, 'x') +
                      QByteArray("\\uD83D\\uDE00\\\"\",\r\n\"a\":1e+999,"
                                 "\n\"b\":[{\"x\":true},null]\n}");
    uniedit::test::checkLexStyleEquivalence(text, UE_LEX_JSON);
  }
  /** Нехватка cache и отмена не могут публиковать фиктивный Ready. */
  void invalidCacheIsExplicit() {
    uniedit::test::DiskIO io(QByteArray("{\"a\":\"value\"}\n").repeated(100));
    try {
      uniedit::lex::PagedDocument paged(io, 1400, 1, 7);
      QCOMPARE(uniedit::lex::runLexer(UE_LEX_JSON, paged), UE_LEX_INVALID);
    } catch (const uniedit::lex::Failure &failure) {
      QCOMPARE(failure.status(), UE_LEX_INVALID);
    }
  }
};
QTEST_MAIN(JSONStylesTest)
#include "json_styles_test.moc"
