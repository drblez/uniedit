#ifndef UNIEDIT_PAGED_DOCUMENT_H
#define UNIEDIT_PAGED_DOCUMENT_H
#include "ILexer.h"
#include "bridge.h"
#include <cstdint>
#include <exception>
#include <memory>

namespace uniedit::lex {
/** Failure переносит только безопасный ue_lex_status внутри native слоя; C ABI ловит его. */
class Failure final : public std::exception {
/** status_ — первый безопасный исход операции без текста источника. */
    ue_lex_status status_;

  public:
/** @param status Безопасный код отказа Lexilla/I/O; сохраняется без message allocation. */
    explicit Failure(ue_lex_status status) : status_(status) {}
/** @return Сохранённый безопасный код отказа. */
    ue_lex_status status() const noexcept {
        return status_;
    }
/** @return Фиксированный русский текст без пути/исходного содержимого; lifetime статический. */
    const char *what() const noexcept override {
        return "ошибка дисковой подсветки";
    }
};
/** PagedIO заимствуется только на полный worker pass; callbacks не удерживают Go pointers.
 * Ошибки I/O/отмены передаются Failure, исходный поток readonly. */
class PagedIO {
  public:
/** Освобождает реализацию интерфейса; физическими файлами владеет worker. */
    virtual ~PagedIO() = default;
/** Проверяет отмену/compute budget; при отказе бросает Failure, не выполняет файловую публикацию. */
    virtual void check() = 0;
/** @param stream Закрытый ID source/styles/lines/states/folds.
 * @param offset Byte offset без сужения.
 * @param out Заимствованный writable buffer до bytes.
 * @param bytes Максимальная ограниченная порция.
 * @return Реально прочитанные байты; ошибка сообщается Failure. */
    virtual uint64_t read(uint32_t stream, uint64_t offset, uint8_t *out, uint32_t bytes) = 0;
/** @param stream Выходной stream; запись Source запрещена.
 * @param offset Byte offset внутри подготовленного выходного потока.
 * @param bytes Заимствованная порция, не сохраняется после вызова.
 * @param length Число байтов порции; short write считается Failure. */
    virtual void write(uint32_t stream, uint64_t offset, const uint8_t *bytes, uint32_t length) = 0;
};
/** CacheStats: peakBytes учитывает resident cache/overhead, readCalls/writeCalls — реальные callback обращения. */
struct CacheStats {
    uint64_t peakBytes = 0, readCalls = 0, writeCalls = 0;
};
/** PagedDocument реализует IDocument над readonly проекцией UTF-8 и дисковыми
 * styles/line index/states/folds. Проекция может содержать недопустимые байты: символы
 * и позиции для них такие же, как у Document эталонной Scintilla с SC_CP_UTF8.
 * Один общий bounded LRU; полного RAM buffer нет.
 * Методы с I/O могут бросать Failure; runLexer переводит его в безопасный status. */
class PagedDocument final : public Scintilla::IDocument {
/** State владеет общим LRU, потоковым CRLF индексом и первым отказом. */
    struct State;
/** state_ — единственный owner private реализации и её bounded cache. */
    std::unique_ptr<State> state_;

  public:
/** @param io Заимствованный backend, живёт дольше документа.
 * @param length Полная длина UTF-8 в байтах, помещается в Sci_Position.
 * @param cacheBytes Подтверждённый бюджет общего cache/overhead.
 * @param pageBytes Размер страницы, не выше UE_LEX_MAX_PAGE; неверные параметры дают Failure. */
    PagedDocument(PagedIO &io, uint64_t length, uint64_t cacheBytes = UE_LEX_MAX_CACHE,
                  uint32_t pageBytes = UE_LEX_MAX_PAGE);
/** Освобождает cache без обещания Flush; успешный pass обязан вызвать finish. */
    ~PagedDocument();
/** Запрещает копирование owner cache; параметр — существующий документ. */
    PagedDocument(const PagedDocument &) = delete;
/** Запрещает присваивание owner cache; ни backend, ни страницы не копируются. */
    PagedDocument &operator=(const PagedDocument &) = delete;
/** @return Первый безопасный исход документа, UE_LEX_OK до отказа. */
    ue_lex_status status() const noexcept;
/** @return Копия фактических peak bytes и callback счётчиков. */
    CacheStats stats() const noexcept;
/** Завершает потоковый индекс. @return Полное число логических строк, пустой текст имеет одну. */
    uint64_t lineCount();
/** Завершает CRLF индекс и сбрасывает dirty cache; Failure запрещает Ready. Sync делает worker отдельно. */
    void finish();
/** @return Поддержанный ABI документа Scintilla dvRelease4. */
    int SCI_METHOD Version() const override;
/** @param status Ненулевой код lexer превращается в Failure(UE_LEX_FAILURE); ноль ничего не меняет. */
    void SCI_METHOD SetErrorStatus(int status) override;
/** @return Полная длина readonly UTF-8 источника в байтах. */
    Sci_Position SCI_METHOD Length() const override;
/** @param buffer Заимствованный выходной buffer не короче length.
 * @param position Нулевая byte позиция источника.
 * @param length Число читаемых байтов; неверный диапазон/ошибка даёт Failure. */
    void SCI_METHOD GetCharRange(char *buffer, Sci_Position position, Sci_Position length) const override;
/** @param position Byte позиция стиля. @return Byte стиля либо ноль вне текста. */
    char SCI_METHOD StyleAt(Sci_Position position) const override;
/** @param position Byte позиция, ограничивается краями текста.
 * @return Номер строки с нуля; поиск по дисковому индексу без RAM массива. */
    Sci_Position SCI_METHOD LineFromPosition(Sci_Position position) const override;
/** @param line Номер строки с нуля. @return Byte начало, ноль для отрицательной, длина для строки за концом. */
    Sci_Position SCI_METHOD LineStart(Sci_Position line) const override;
/** @param line Номер строки с нуля. @return Fold level, по умолчанию 0x400 вне диапазона. */
    int SCI_METHOD GetLevel(Sci_Position line) const override;
/** @param line Существующая/dummy строка. @param level Новый fold bitmask.
 * @return Прежний level; недопустимый индекс даёт Failure. */
    int SCI_METHOD SetLevel(Sci_Position line, int level) override;
/** @param line Номер строки с нуля. @return Lexer state либо ноль вне диапазона. */
    int SCI_METHOD GetLineState(Sci_Position line) const override;
/** @param line Существующая/dummy строка. @param state Новый lexer state.
 * @return Прежний state; недопустимый индекс даёт Failure. */
    int SCI_METHOD SetLineState(Sci_Position line, int state) override;
/** @param position Начальная byte позиция последующих SetStyleFor/SetStyles; неверная даёт Failure. */
    void SCI_METHOD StartStyling(Sci_Position position) override;
/** @param length Число UTF-8 байтов от текущего styling cursor.
 * @param style Повторяемый byte стиля. @return true при полном успехе; ошибка даёт Failure. */
    bool SCI_METHOD SetStyleFor(Sci_Position length, char style) override;
/** @param length Число styles от текущего cursor.
 * @param styles Заимствованные bytes, не короче length. @return true при успехе; ошибка даёт Failure. */
    bool SCI_METHOD SetStyles(Sci_Position length, const char *styles) override;
/** @param indicator Выбор индикатора; поддерживается только очистка без сохранения. */
    void SCI_METHOD DecorationSetCurrentIndicator(int indicator) override;
/** @param position Начало диапазона; @param value Ноль очищает отсутствующие индикаторы.
 * @param length Длина диапазона; ненулевое value даёт Failure(UE_LEX_UNSUPPORTED). */
    void SCI_METHOD DecorationFillRange(Sci_Position position, int value, Sci_Position length) override;
/** @param start Первая byte позиция. @param end Конец полуоткрытого диапазона.
 * Сохраняет объединённый changed span без изменения текста; неверный диапазон даёт Failure. */
    void SCI_METHOD ChangeLexerState(Sci_Position start, Sci_Position end) override;
/** @return 65001: вход — проекция UTF-8, недопустимые байты разбираются как в Scintilla. */
    int SCI_METHOD CodePage() const override;
/** @param ch Не используется для UTF-8. @return false, DBCS кодировки не передаются Lexilla. */
    bool SCI_METHOD IsDBCSLeadByte(char ch) const override;
/** @return nullptr и статус UE_LEX_NEEDS_CONTIGUOUS: полный buffer не выделяется.
 * Caller отключает цвет, сохраняя текст/историю. */
    const char *SCI_METHOD BufferPointer() override;
/** @param line Номер строки с нуля. @return Колонки отступа с табуляцией 8; переполнение даёт Failure. */
    int SCI_METHOD GetLineIndentation(Sci_Position line) override;
/** @param line Номер строки с нуля. @return Byte позиция конца без CR/LF, с корректным CRLF. */
    Sci_Position SCI_METHOD LineEnd(Sci_Position line) const override;
/** @param start Byte позиция начала. @param offset Смещение в символах; недопустимый
 * байт — отдельный символ, как в Document::GetRelativePosition Scintilla.
 * @return Новая byte позиция либо -1 вне текста. */
    Sci_Position SCI_METHOD GetRelativePosition(Sci_Position start, Sci_Position offset) const override;
/** @param position Byte позиция начала символа.
 * @param width Необязательный output длины UTF-8 в байтах.
 * @return Unicode scalar, 0xDC80 + байт с width=1 для недопустимой последовательности
 * (классификация UTF8Classify Scintilla) либо ноль вне текста (width=1). */
    int SCI_METHOD GetCharacterAndWidth(Sci_Position position, Sci_Position *width) const override;
};
/** @param language Закрытый UE_LEX_JSON/XML.
 * @return Новый настроенный lexer; caller вызывает Release. Отказ даёт Failure, dynamic plugins отсутствуют. */
Scintilla::ILexer5 *configuredLexer(uint32_t language);
/** @param language Закрытый JSON/XML lexer.
 * @param document Заимствованный readonly paged источник с собственными derived streams.
 * @return Безопасный status полного Lex/Fold/finish; исключения наружу не выходят. */
ue_lex_status runLexer(uint32_t language, PagedDocument &document) noexcept;
} // namespace uniedit::lex
#endif
