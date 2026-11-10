// Узкий Lexilla C ABI, без Qt и динамической загрузки лексеров.
#include "ILexer.h"
#include "Lexilla.h"
#include "paged_document.h"
#include <cstring>
#include <limits>
#include <memory>
#include <mutex>
#include <string_view>

namespace uniedit::lex {
namespace {
/** Property хранит пару неизменяемых строк имени/значения свойства lexer. */
struct Property {
    const char *name, *value;
};
/** jsonProperties включает fold и строгий JSON без comments, с escape styling. */
constexpr Property jsonProperties[] = {{"fold", "1"},
                                       {"fold.compact", "0"},
                                       {"lexer.json.allow.comments", "0"},
                                       {"lexer.json.escape.sequence", "1"}};
/** jsonWords задаёт фиксированные JSON/JSON-LD списки ключевых слов. */
constexpr const char *jsonWords[] = {
    "false null true", "@base @context @container @graph @id @index @language @list @nest @none @prefix "
                       "@propagate @protected @reverse @set @type @value @version @vocab"};
/** xmlProperties включает XML fold и запрещает ASP/PHP/scripts/template расширения. */
constexpr Property xmlProperties[] = {{"fold", "1"},
                                      {"fold.compact", "1"},
                                      {"fold.html", "1"},
                                      {"fold.hypertext.comment", "1"},
                                      {"fold.xml.at.tag.open", "1"},
                                      {"html.tags.case.sensitive", "1"},
                                      {"lexer.html.allow.asp", "0"},
                                      {"lexer.html.allow.php", "0"},
                                      {"lexer.html.django", "0"},
                                      {"lexer.html.mako", "0"},
                                      {"lexer.xml.allow.asp", "0"},
                                      {"lexer.xml.allow.php", "0"},
                                      {"lexer.xml.allow.scripts", "0"}};
/** xmlWords оставляет внешние keyword списки пустыми для XML. */
constexpr const char *xmlWords[] = {"", "", "", "", "", ""};
/** Configuration связывает имя статически доступного lexer и фиксированные свойства/списки с точными counts. */
struct Configuration {
    const char *name;
    const Property *properties;
    uint32_t propertyCount;
    const char *const *words;
    uint32_t wordCount;
};
/** config выбирает только встроенный JSON/XML; неизвестный language даёт Failure. */
Configuration config(uint32_t language) {
    switch (language) {
    case UE_LEX_JSON:
        return {"json", jsonProperties, 4, jsonWords, 2};
    case UE_LEX_XML:
        return {"xml", xmlProperties, 13, xmlWords, 6};
    default:
        throw Failure(UE_LEX_INVALID);
    }
}
/** Release вызывает ILexer5::Release вместо delete при любом исходе pass. */
struct Release {
/** operator() освобождает ненулевой lexer по его ABI, не бросая исключений. */
    void operator()(Scintilla::ILexer5 *lexer) const noexcept {
        if (lexer)
            lexer->Release();
    }
};
/** CallbackIO заимствует проверенные C callbacks ровно на время синхронного worker pass. */
class CallbackIO final : public PagedIO {
/** callbacks_ живут дольше адаптера; require переводит закрытый status в Failure. */
    const ue_lex_callbacks &callbacks_;
/** require отвергает неизвестный код и не подменяет ошибку успешным результатом. */
    static void require(uint32_t status) {
        if (status > UE_LEX_UNSUPPORTED)
            throw Failure(UE_LEX_INVALID);
        if (status != UE_LEX_OK)
            throw Failure(ue_lex_status(status));
    }

  public:
/** Конструктор private адаптера заимствует проверенную callback таблицу без копии Go pointers. */
    explicit CallbackIO(const ue_lex_callbacks &callbacks) : callbacks_(callbacks) {}
/** check вызывает отмену/compute budget callback текущего pass. */
    void check() override {
        require(callbacks_.check(callbacks_.context));
    }
/** read ограничивает фактическую длину callback запрошенными bytes, сохраняя Failure. */
    uint64_t read(uint32_t stream, uint64_t offset, uint8_t *out, uint32_t bytes) override {
        uint64_t actual = 0;
        require(callbacks_.read(callbacks_.context, stream, offset, out, bytes, &actual));
        if (actual > bytes)
            throw Failure(UE_LEX_IO);
        return actual;
    }
/** write передаёт ограниченную borrowed portion в выходной stream и требует полного успеха. */
    void write(uint32_t stream, uint64_t offset, const uint8_t *bytes, uint32_t length) override {
        require(callbacks_.write(callbacks_.context, stream, offset, bytes, length));
    }
};
/** guarded ловит Failure/bad_alloc/прочие исключения, возвращая только безопасный C status. */
template <class Action> ue_lex_status guarded(Action &&action) noexcept {
    try {
        return action();
    } catch (const Failure &error) {
        return error.status();
    } catch (const std::bad_alloc &) {
        return UE_LEX_RESOURCE;
    } catch (...) {
        return UE_LEX_FAILURE;
    }
}
} // namespace
Scintilla::ILexer5 *configuredLexer(uint32_t language) {
    const auto options = config(language);
    static std::mutex factoryMutex;
    std::unique_ptr<Scintilla::ILexer5, Release> lexer;
    {
        std::lock_guard<std::mutex> lock(factoryMutex);
        lexer.reset(CreateLexer(options.name));
    }
    if (!lexer || lexer->Version() != Scintilla::lvRelease5)
        throw Failure(UE_LEX_FAILURE);
    for (uint32_t index = 0; index < options.propertyCount; ++index)
        lexer->PropertySet(options.properties[index].name, options.properties[index].value);
    for (uint32_t index = 0; index < options.wordCount; ++index)
        lexer->WordListSet(int(index), options.words[index]);
    return lexer.release();
}
ue_lex_status runLexer(uint32_t language, PagedDocument &document) noexcept {
    return guarded([&]() -> ue_lex_status {
        if (document.status() != UE_LEX_OK)
            return document.status();
        std::unique_ptr<Scintilla::ILexer5, Release> lexer(configuredLexer(language));
        lexer->Lex(0, document.Length(), 0, &document);
        if (document.status() != UE_LEX_OK)
            return document.status();
        lexer->Fold(0, document.Length(), 0, &document);
        if (document.status() != UE_LEX_OK)
            return document.status();
        document.finish();
        return UE_LEX_OK;
    });
}
} // namespace uniedit::lex

extern "C" ue_lex_status ue_lex_run(const ue_lex_request *request, const ue_lex_callbacks *callbacks,
                                    ue_lex_result *result) noexcept {
    using namespace uniedit::lex;
    if (!request || !callbacks || !result || request->size != sizeof(*request) ||
        request->major != UE_LEX_ABI_MAJOR || callbacks->size != sizeof(*callbacks) ||
        callbacks->major != UE_LEX_ABI_MAJOR || !callbacks->context || !callbacks->read ||
        !callbacks->write || !callbacks->check || result->size != sizeof(*result) ||
        result->major != UE_LEX_ABI_MAJOR)
        return UE_LEX_INVALID;
    const auto savedSize = result->size;
    *result = {};
    result->size = savedSize;
    result->major = UE_LEX_ABI_MAJOR;
    result->operation_id = request->operation_id;
    result->generation_id = request->generation_id;
    const auto status = guarded([&]() -> ue_lex_status {
        if (!request->operation_id || !request->generation_id)
            return UE_LEX_INVALID;
        config(request->language);
        CallbackIO io(*callbacks);
        PagedDocument document(io, request->source_bytes, request->cache_bytes, request->page_bytes);
        const auto outcome = runLexer(request->language, document);
        result->peak_cache_bytes = document.stats().peakBytes;
        if (outcome != UE_LEX_OK)
            return outcome;
        result->lines = document.lineCount();
        result->style_bytes = request->source_bytes;
        result->state_bytes = (result->lines + 1) * 4;
        result->fold_bytes = result->state_bytes;
        return UE_LEX_OK;
    });
    result->status = status;
    return status;
}
extern "C" ue_lex_status ue_lex_config_counts(uint32_t language, uint32_t *properties,
                                              uint32_t *words) noexcept {
    using namespace uniedit::lex;
    return guarded([&]() -> ue_lex_status {
        if (!properties || !words)
            return UE_LEX_INVALID;
        *properties = 0;
        *words = 0;
        const auto options = config(language);
        *properties = options.propertyCount;
        *words = options.wordCount;
        return UE_LEX_OK;
    });
}
extern "C" ue_lex_status ue_lex_config_entry(uint32_t language, uint32_t kind, uint32_t index, uint8_t *out,
                                             uint32_t capacity, uint32_t *written) noexcept {
    using namespace uniedit::lex;
    return guarded([&]() -> ue_lex_status {
        if (!written || (!out && capacity))
            return UE_LEX_INVALID;
        *written = 0;
        const auto options = config(language);
        const char *value = nullptr;
        if ((kind == 1 || kind == 2) && index < options.propertyCount)
            value = kind == 1 ? options.properties[index].name : options.properties[index].value;
        else if (kind == 3 && index < options.wordCount)
            value = options.words[index];
        else
            return UE_LEX_INVALID;
        const auto length = std::strlen(value);
        if (length > capacity)
            return UE_LEX_RESOURCE;
        if (length)
            std::memcpy(out, value, length);
        *written = uint32_t(length);
        return UE_LEX_OK;
    });
}
