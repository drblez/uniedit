#ifndef UNIEDIT_PAGED_DOCUMENT_H
#define UNIEDIT_PAGED_DOCUMENT_H
#include "ILexer.h"
#include "bridge.h"
#include <cstdint>
#include <exception>
#include <memory>

namespace uniedit::lex {
class Failure final : public std::exception {
    ue_lex_status status_;

  public:
    explicit Failure(ue_lex_status status) : status_(status) {}
    ue_lex_status status() const noexcept {
        return status_;
    }
    const char *what() const noexcept override {
        return "ошибка дисковой подсветки";
    }
};
class PagedIO {
  public:
    virtual ~PagedIO() = default;
    virtual void check() = 0;
    virtual uint64_t read(uint32_t stream, uint64_t offset, uint8_t *out, uint32_t bytes) = 0;
    virtual void write(uint32_t stream, uint64_t offset, const uint8_t *bytes, uint32_t length) = 0;
};
struct CacheStats {
    uint64_t peakBytes = 0, readCalls = 0, writeCalls = 0;
};
class PagedDocument final : public Scintilla::IDocument {
    struct State;
    std::unique_ptr<State> state_;

  public:
    PagedDocument(PagedIO &io, uint64_t length, uint64_t cacheBytes = UE_LEX_MAX_CACHE,
                  uint32_t pageBytes = UE_LEX_MAX_PAGE);
    ~PagedDocument();
    PagedDocument(const PagedDocument &) = delete;
    PagedDocument &operator=(const PagedDocument &) = delete;
    ue_lex_status status() const noexcept;
    CacheStats stats() const noexcept;
    uint64_t lineCount();
    void finish();
    int SCI_METHOD Version() const override;
    void SCI_METHOD SetErrorStatus(int status) override;
    Sci_Position SCI_METHOD Length() const override;
    void SCI_METHOD GetCharRange(char *buffer, Sci_Position position, Sci_Position length) const override;
    char SCI_METHOD StyleAt(Sci_Position position) const override;
    Sci_Position SCI_METHOD LineFromPosition(Sci_Position position) const override;
    Sci_Position SCI_METHOD LineStart(Sci_Position line) const override;
    int SCI_METHOD GetLevel(Sci_Position line) const override;
    int SCI_METHOD SetLevel(Sci_Position line, int level) override;
    int SCI_METHOD GetLineState(Sci_Position line) const override;
    int SCI_METHOD SetLineState(Sci_Position line, int state) override;
    void SCI_METHOD StartStyling(Sci_Position position) override;
    bool SCI_METHOD SetStyleFor(Sci_Position length, char style) override;
    bool SCI_METHOD SetStyles(Sci_Position length, const char *styles) override;
    void SCI_METHOD DecorationSetCurrentIndicator(int indicator) override;
    void SCI_METHOD DecorationFillRange(Sci_Position position, int value, Sci_Position length) override;
    void SCI_METHOD ChangeLexerState(Sci_Position start, Sci_Position end) override;
    int SCI_METHOD CodePage() const override;
    bool SCI_METHOD IsDBCSLeadByte(char ch) const override;
    const char *SCI_METHOD BufferPointer() override;
    int SCI_METHOD GetLineIndentation(Sci_Position line) override;
    Sci_Position SCI_METHOD LineEnd(Sci_Position line) const override;
    Sci_Position SCI_METHOD GetRelativePosition(Sci_Position start, Sci_Position offset) const override;
    int SCI_METHOD GetCharacterAndWidth(Sci_Position position, Sci_Position *width) const override;
};
Scintilla::ILexer5 *configuredLexer(uint32_t language);
ue_lex_status runLexer(uint32_t language, PagedDocument &document) noexcept;
} // namespace uniedit::lex
#endif
