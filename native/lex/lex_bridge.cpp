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
constexpr Property developmentProperties[] = {{"fold", "1"}};
constexpr Property goProperties[] = {{"fold", "1"}, {"lexer.cpp.backquoted.strings", "1"}};
constexpr Property jsProperties[] = {{"fold", "1"}, {"lexer.cpp.backquoted.strings", "1"}, {"lexer.cpp.escape.sequence", "1"}};
constexpr Property htmlProperties[] = {{"fold", "1"}, {"lexer.html.allow.asp", "0"}, {"lexer.html.allow.php", "0"}};
constexpr const char *cppWords[] = {"alignas alignof asm auto bool break case catch char class const constexpr continue decltype default delete do double else enum explicit export extern false float for friend goto if inline int long namespace new noexcept nullptr operator private protected public register reinterpret_cast return short signed sizeof static static_assert struct switch template this thread_local throw true try typedef typeid typename union unsigned using virtual void volatile wchar_t while"};
constexpr const char *goWords[] = {"break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var true false nil bool byte complex64 complex128 error float32 float64 int int8 int16 int32 int64 rune string uint uint8 uint16 uint32 uint64 uintptr"};
constexpr const char *pythonWords[] = {"False None True and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield"};
constexpr const char *javascriptWords[] = {"abstract any as async await bigint boolean break case catch class const constructor continue debugger declare default delete do else enum export extends false finally for from function get if implements import in instanceof interface keyof let module namespace never new null number object of package private protected public readonly return set static string super switch symbol this throw true try type typeof undefined unique unknown var void while with yield"};
constexpr const char *sqlWords[] = {"add all alter and any as asc begin between by case check column commit constraint create cross database default delete desc distinct drop else end except exists false foreign from full function grant group having in index inner insert intersect into is join key left like limit not null offset on or order outer primary procedure references returning right rollback schema select set table then top transaction trigger true union unique update using values view when where with"};
constexpr const char *shellWords[] = {"alias bg break case cd command continue declare do done echo elif else esac eval exec exit export false fg fi for function getopts hash if in jobs kill let local printf pwd read readonly return set shift source test then time trap true type typeset ulimit umask unalias unset until wait while"};
constexpr const char *yamlWords[] = {"false null true yes no on off"};
constexpr const char *rustWords[] = {"Self as async await break const continue crate dyn else enum extern false fn for if impl in let loop match mod move mut pub ref return self static struct super trait true type unsafe use where while"};
constexpr const char *javaWords[] = {"abstract assert boolean break byte case catch char class const continue default do double else enum extends final finally float for goto if implements import instanceof int interface long native new package private protected public record return sealed short static strictfp super switch synchronized this throw throws transient true false null try var void volatile while yield"};
constexpr const char *csharpWords[] = {"abstract as async await base bool break byte case catch char checked class const continue decimal default delegate do double else enum event explicit extern false finally fixed float for foreach goto if implicit in int interface internal is lock long namespace new null object operator out override params private protected public readonly record ref return sbyte sealed short sizeof stackalloc static string struct switch this throw true try typeof uint ulong unchecked unsafe ushort using var virtual void volatile while yield"};
/** Configuration связывает имя статически доступного lexer и фиксированные свойства/списки с точными counts. */
struct Configuration {
    const char *name;
    const Property *properties;
    uint32_t propertyCount;
    const char *const *words;
    uint32_t wordCount;
};
/** config выбирает встроенный лексер; неизвестный язык даёт Failure. */
Configuration config(uint32_t language) {
    switch (language) {
    case UE_LEX_JSON:
        return {"json", jsonProperties, 4, jsonWords, 2};
    case UE_LEX_XML:
        return {"xml", xmlProperties, 13, xmlWords, 6};
    case UE_LEX_CPP:
        return {"cpp", developmentProperties, 1, cppWords, 1};
    case UE_LEX_GO:
        return {"cpp", goProperties, 2, goWords, 1};
    case UE_LEX_PYTHON:
        return {"python", developmentProperties, 1, pythonWords, 1};
    case UE_LEX_JAVASCRIPT:
        return {"cpp", jsProperties, 3, javascriptWords, 1};
    case UE_LEX_SQL:
        return {"sql", developmentProperties, 1, sqlWords, 1};
    case UE_LEX_SHELL:
        return {"bash", developmentProperties, 1, shellWords, 1};
    case UE_LEX_HTML:
        return {"hypertext", htmlProperties, 3, nullptr, 0};
    case UE_LEX_CSS:
        return {"css", developmentProperties, 1, nullptr, 0};
    case UE_LEX_YAML:
        return {"yaml", developmentProperties, 1, yamlWords, 1};
    case UE_LEX_MARKDOWN:
        return {"markdown", developmentProperties, 1, nullptr, 0};
    case UE_LEX_INI:
        return {"props", developmentProperties, 1, nullptr, 0};
    case UE_LEX_MAKEFILE:
        return {"makefile", developmentProperties, 1, nullptr, 0};
    case UE_LEX_DIFF:
        return {"diff", developmentProperties, 1, nullptr, 0};
    case UE_LEX_RUST:
        return {"rust", developmentProperties, 1, rustWords, 1};
    case UE_LEX_JAVA:
        return {"cpp", developmentProperties, 1, javaWords, 1};
    case UE_LEX_CSHARP:
        return {"cpp", developmentProperties, 1, csharpWords, 1};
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
