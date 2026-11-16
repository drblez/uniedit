#include "paged_document.h"
#include <algorithm>
#include <array>
#include <cstring>
#include <limits>
#include <list>
#include <unordered_map>
#include <vector>

namespace uniedit::lex {
namespace {
/** fixedWorkingBytes учитывает рабочий buffer; entryOverhead/nodeCharge консервативно резервируют map/list/allocator overhead. */
constexpr uint64_t fixedWorkingBytes = 128 * 1024, entryOverhead = 512, nodeCharge = 480;
/** readLE декодирует ограниченное little-endian число без native alignment требований. */
uint64_t readLE(const uint8_t *data, size_t bytes) {
    uint64_t value = 0;
    for (size_t i = 0; i < bytes; ++i)
        value |= uint64_t(data[i]) << (i * 8);
    return value;
}
/** writeLE кодирует младшие bytes little-endian числа в уже проверенный buffer. */
void writeLE(uint8_t *data, uint64_t value, size_t bytes) {
    for (size_t i = 0; i < bytes; ++i)
        data[i] = uint8_t(value >> (i * 8));
}
/** Key идентифицирует страницу одного из пяти streams; page — ordinal, не byte offset. */
struct Key {
    uint32_t stream;
    uint64_t page;
/** operator== сравнивает stream и ordinal страницы без доступа к данным. */
    bool operator==(const Key &other) const {
        return stream == other.stream && page == other.page;
    }
};
/** KeyHash смешивает stream и ordinal для bounded map cache. */
struct KeyHash {
/** operator() возвращает hash только numeric metadata страницы. */
    size_t operator()(const Key &key) const noexcept {
        return std::hash<uint64_t>{}(key.page) ^ (size_t(key.stream) << 1);
    }
};
/** Маски результата utf8Classify, как UTF8MaskWidth/UTF8MaskInvalid
 * в third_party/scintilla/src/UniConversion.h:75. */
constexpr int utf8MaskWidth = 0x7, utf8MaskInvalid = 0x8;
/** utf8BytesOfLead равна таблице UTF8BytesOfLead
 * third_party/scintilla/src/UniConversion.cxx:310-327: C2-DF — 2, E0-EF — 3, F0-F4 — 4. */
int utf8BytesOfLead(uint8_t lead) {
    return lead >= 0xf5 ? 1 : lead >= 0xf0 ? 4 : lead >= 0xe0 ? 3 : lead >= 0xc2 ? 2 : 1;
}
/** utf8IsTrailByte — UTF8IsTrailByte из third_party/scintilla/src/UniConversion.h:58. */
bool utf8IsTrailByte(uint8_t ch) {
    return ch >= 0x80 && ch < 0xc0;
}
/** utf8Classify — копия UTF8Classify из third_party/scintilla/src/UniConversion.cxx:339-408
 * (Scintilla 5.6.9). Библиотека подсветки собирается без ядра Scintilla, а стили обязаны
 * совпадать с эталонной Scintilla, поэтому классификация повторена дословно.
 * @return Ширина первого символа и utf8MaskInvalid для недопустимой последовательности;
 * несимволы *FFFE, *FFFF и FDD0..FDEF недопустимы с шириной 3 или 4. */
int utf8Classify(const unsigned char *us, size_t len) noexcept {
    if (us[0] < 0x80)
        return 1;
    const size_t byteCount = size_t(utf8BytesOfLead(us[0]));
    if (byteCount == 1 || byteCount > len)
        return utf8MaskInvalid | 1;
    if (!utf8IsTrailByte(us[1]))
        return utf8MaskInvalid | 1;
    switch (byteCount) {
    case 2:
        return 2;
    case 3:
        if (utf8IsTrailByte(us[2])) {
            // Избыточная длина.
            if ((*us == 0xe0) && ((us[1] & 0xe0) == 0x80))
                return utf8MaskInvalid | 1;
            // Суррогат.
            if ((*us == 0xed) && ((us[1] & 0xe0) == 0xa0))
                return utf8MaskInvalid | 1;
            // Несимвол U+FFFE.
            if ((*us == 0xef) && (us[1] == 0xbf) && (us[2] == 0xbe))
                return utf8MaskInvalid | 3;
            // Несимвол U+FFFF.
            if ((*us == 0xef) && (us[1] == 0xbf) && (us[2] == 0xbf))
                return utf8MaskInvalid | 3;
            // Несимволы U+FDD0..U+FDEF.
            if ((*us == 0xef) && (us[1] == 0xb7) &&
                (((us[2] & 0xf0) == 0x90) || ((us[2] & 0xf0) == 0xa0)))
                return utf8MaskInvalid | 3;
            return 3;
        }
        break;
    default:
        if (utf8IsTrailByte(us[2]) && utf8IsTrailByte(us[3])) {
            // Несимволы *FFFE и *FFFF.
            if (((us[1] & 0xf) == 0xf) && (us[2] == 0xbf) && ((us[3] == 0xbe) || (us[3] == 0xbf)))
                return utf8MaskInvalid | 4;
            if (*us == 0xf4) {
                // Значение больше U+10FFFF.
                if (us[1] > 0x8f)
                    return utf8MaskInvalid | 1;
            } else if ((*us == 0xf0) && ((us[1] & 0xf0) == 0x80)) {
                // Избыточная длина.
                return utf8MaskInvalid | 1;
            }
            return 4;
        }
        break;
    }
    return utf8MaskInvalid | 1;
}
} // namespace
/** State сериализует один полный lexer pass; shared cache, sizes, work и CRLF carry ограничены бюджетом.
 * length/budget/capacity/styled/scanOffset/lines задают границы и прогресс;
 * statistics/failure сохраняют реальные счётчики и первый отказ. */
struct PagedDocument::State {
/** Page владеет data, dirty отмечает необходимость flush; lru связывает узел общего cache. */
    struct Page {
        std::vector<uint8_t> data;
        bool dirty = false;
        std::list<Key>::iterator lru;
    };
    PagedIO &io;
    uint64_t length, budget, capacity, baseCharge = 0, styled = 0, scanOffset = 0, lines = 1;
    uint32_t pageBytes;
    std::array<uint64_t, 5> sizes{};
    std::array<uint8_t, UE_LEX_MAX_PAGE> work{};
    std::unordered_map<Key, Page, KeyHash> cache;
    std::list<Key> lru;
    CacheStats statistics;
    ue_lex_status failure = UE_LEX_OK;
    bool pendingCR = false, indexed = false, dummy = false, changed = false;
    uint64_t changedStart = 0, changedEnd = 0;
/** State проверяет бюджет/Sci_Position и резервирует cache buckets до начала прохода. */
    State(PagedIO &backend, uint64_t bytes, uint64_t cacheBytes, uint32_t page)
        : io(backend), length(bytes), budget(cacheBytes), pageBytes(page) {
        if (!pageBytes || pageBytes > UE_LEX_MAX_PAGE ||
            length > uint64_t(std::numeric_limits<Sci_Position>::max()) || budget > UE_LEX_MAX_CACHE ||
            budget < fixedWorkingBytes + 4 * (uint64_t(pageBytes) + entryOverhead))
            throw Failure(UE_LEX_INVALID);
        capacity = (budget - fixedWorkingBytes) / (uint64_t(pageBytes) + entryOverhead);
        cache.reserve(size_t(capacity));
        // Buckets выделяются reserve сразу, даже когда страниц ещё нет.
        // 480 bytes/entry консервативно покрывают map/list nodes и malloc overhead;
        // исходные/стилевые/state/fold страницы используют один общий pool.
        static_assert(sizeof(Page) + sizeof(Key) + 4 * sizeof(void *) < nodeCharge);
        baseCharge = fixedWorkingBytes + uint64_t(cache.bucket_count()) * sizeof(void *);
        if (baseCharge > budget || capacity > (budget - baseCharge) / (uint64_t(pageBytes) + nodeCharge))
            throw Failure(UE_LEX_RESOURCE);
        statistics.peakBytes = baseCharge;
        sizes = {length, length, 8, 4, 4};
        word(UE_LEX_LINES, 0, 0, 8);
        word(UE_LEX_STATES, 0, 0, 4);
        word(UE_LEX_FOLDS, 0, 0x400, 4);
    }
/** fail сохраняет первый безопасный отказ и прекращает native обработку через Failure. */
    [[noreturn]] void fail(ue_lex_status status) {
        if (failure == UE_LEX_OK)
            failure = status;
        throw Failure(failure);
    }
/** check подтверждает отсутствие прежней ошибки и вызывает бюджет/отмену backend. */
    void check() {
        if (failure != UE_LEX_OK)
            throw Failure(failure);
        try {
            io.check();
        } catch (const Failure &error) {
            failure = error.status();
            throw;
        }
    }
/** flush пишет только dirty portion существующей длины stream, не помечая успех при ошибке. */
    void flush(const Key &key, Page &page) {
        if (!page.dirty)
            return;
        check();
        const auto offset = key.page * pageBytes;
        const auto count = uint32_t(std::min<uint64_t>(pageBytes, sizes[key.stream] - offset));
        try {
            io.write(key.stream, offset, page.data.data(), count);
            ++statistics.writeCalls;
            page.dirty = false;
        } catch (const Failure &error) {
            failure = error.status();
            throw;
        }
    }
/** page продвигает LRU hit либо flush/evict одного victim перед загрузкой новой страницы. */
    Page &page(uint32_t stream, uint64_t number) {
        check();
        const Key key{stream, number};
        auto found = cache.find(key);
        if (found != cache.end()) {
            lru.splice(lru.begin(), lru, found->second.lru);
            return found->second;
        }
        if (cache.size() == capacity) {
            const auto victim = lru.back();
            auto old = cache.find(victim);
            flush(victim, old->second);
            cache.erase(old);
            lru.pop_back();
        }
        Page next;
        next.data.resize(pageBytes, 0);
        const auto offset = number * pageBytes;
        const auto wanted = uint32_t(std::min<uint64_t>(pageBytes, sizes[stream] - offset));
        try {
            const auto count = io.read(stream, offset, next.data.data(), wanted);
            ++statistics.readCalls;
            if (count > wanted || (stream == UE_LEX_SOURCE && count != wanted))
                fail(UE_LEX_IO);
        } catch (const Failure &error) {
            failure = error.status();
            throw;
        }
        lru.push_front(key);
        try {
            next.lru = lru.begin();
            auto inserted = cache.emplace(key, std::move(next));
            statistics.peakBytes =
                std::max(statistics.peakBytes,
                         baseCharge + uint64_t(cache.size()) * (uint64_t(pageBytes) + nodeCharge));
            return inserted.first->second;
        } catch (...) {
            lru.pop_front();
            throw;
        }
    }
/** read переносит проверенный диапазон через общий cache; source short read запрещён. */
    void read(uint32_t stream, uint64_t offset, uint8_t *out, uint64_t bytes) {
        check();
        if (stream >= sizes.size() || offset > sizes[stream] || bytes > sizes[stream] - offset ||
            (!out && bytes))
            fail(UE_LEX_INVALID);
        while (bytes) {
            auto &entry = page(stream, offset / pageBytes);
            const auto local = uint32_t(offset % pageBytes);
            const auto count = uint32_t(std::min<uint64_t>(bytes, pageBytes - local));
            std::memcpy(out, entry.data.data() + local, count);
            out += count;
            offset += count;
            bytes -= count;
        }
    }
/** write помечает derived страницы dirty; source и выход за объявленные sizes запрещены. */
    void write(uint32_t stream, uint64_t offset, const uint8_t *bytes, uint64_t length) {
        check();
        if (stream == UE_LEX_SOURCE || stream >= sizes.size() || offset > sizes[stream] ||
            length > sizes[stream] - offset || (!bytes && length))
            fail(UE_LEX_INVALID);
        while (length) {
            auto &entry = page(stream, offset / pageBytes);
            const auto local = uint32_t(offset % pageBytes);
            const auto count = uint32_t(std::min<uint64_t>(length, pageBytes - local));
            std::memcpy(entry.data.data() + local, bytes, count);
            entry.dirty = true;
            bytes += count;
            offset += count;
            length -= count;
        }
    }
/** word читает одно LE число line-index/state/fold с заданной шириной. */
    uint64_t word(uint32_t stream, uint64_t index, size_t width) {
        std::array<uint8_t, 8> bytes{};
        read(stream, index * width, bytes.data(), width);
        return readLE(bytes.data(), width);
    }
/** word записывает одно LE число в ограниченный derived stream. */
    void word(uint32_t stream, uint64_t index, uint64_t value, size_t width) {
        std::array<uint8_t, 8> bytes{};
        writeLE(bytes.data(), value, width);
        write(stream, index * width, bytes.data(), width);
    }
/** byte читает один исходный UTF-8 byte через тот же bounded cache. */
    uint8_t byte(uint64_t offset) {
        uint8_t result = 0;
        read(UE_LEX_SOURCE, offset, &result, 1);
        return result;
    }
/** charBytes читает символ, начинающийся в at, длиной по ведущему байту; за концом
 * текста — нули, как CellBuffer::UCharAt Scintilla. @return Число байтов по ведущему. */
    int charBytes(uint64_t at, std::array<uint8_t, 4> &bytes) {
        bytes = {byte(at), 0, 0, 0};
        const int width = utf8BytesOfLead(bytes[0]);
        for (int index = 1; index < width && at + uint64_t(index) < length; ++index)
            bytes[size_t(index)] = byte(at + uint64_t(index));
        return width;
    }
/** inGoodUTF8 повторяет Document::InGoodUTF8 (third_party/scintilla/src/Document.cxx:802-826):
 * находится ли байт продолжения pos внутри корректного символа, начало которого — start. */
    bool inGoodUTF8(uint64_t pos, uint64_t &start) {
        uint64_t trail = pos;
        while (trail > 0 && pos - trail < 4 && utf8IsTrailByte(byte(trail - 1)))
            --trail;
        start = trail > 0 ? trail - 1 : trail;
        std::array<uint8_t, 4> bytes{};
        const int width = charBytes(start, bytes);
        if (width == 1 || pos - start > uint64_t(width - 1))
            return false;
        return !(utf8Classify(bytes.data(), size_t(width)) & utf8MaskInvalid);
    }
/** appendLine дописывает начало строки на диск и инициализирует state/fold без RAM массива. */
    void appendLine(uint64_t start) {
        if (lines >= uint64_t(std::numeric_limits<int64_t>::max()) / 8)
            fail(UE_LEX_RESOURCE);
        const auto index = lines++;
        sizes[UE_LEX_LINES] = lines * 8;
        sizes[UE_LEX_STATES] = lines * 4;
        sizes[UE_LEX_FOLDS] = lines * 4;
        word(UE_LEX_LINES, index, start, 8);
        word(UE_LEX_STATES, index, 0, 4);
        word(UE_LEX_FOLDS, index, 0x400, 4);
    }
/** finishIndex завершает pending CR, добавляя отдельную dummy state/fold запись.
 * Незавершённая последовательность UTF-8 в конце — недопустимые байты, как в Scintilla. */
    void finishIndex() {
        if (pendingCR) {
            appendLine(length);
            pendingCR = false;
        }
        indexed = true;
        if (!dummy) {
            sizes[UE_LEX_STATES] = (lines + 1) * 4;
            sizes[UE_LEX_FOLDS] = (lines + 1) * 4;
            word(UE_LEX_STATES, lines, 0, 4);
            word(UE_LEX_FOLDS, lines, 0x400, 4);
            dummy = true;
        }
    }
/** scan лениво индексирует до требуемой строки/позиции, сливая CRLF через границы страниц.
 * Байты не проверяются на UTF-8: проекция может содержать недопустимые байты, а строки
 * Scintilla делят только CR и LF. */
    void scan(uint64_t position, uint64_t wantedLine, bool needLine) {
        check();
        while (!indexed && (needLine ? lines <= wantedLine : scanOffset <= position)) {
            if (scanOffset == length) {
                finishIndex();
                break;
            }
            const auto count = uint32_t(std::min<uint64_t>(work.size(), length - scanOffset));
            read(UE_LEX_SOURCE, scanOffset, work.data(), count);
            for (uint32_t index = 0; index < count; ++index) {
                const auto ch = work[index];
                const auto at = scanOffset++;
                if (pendingCR) {
                    pendingCR = false;
                    if (ch == '\n') {
                        appendLine(at + 1);
                        continue;
                    }
                    appendLine(at);
                }
                if (ch == '\r')
                    pendingCR = true;
                else if (ch == '\n')
                    appendLine(at + 1);
            }
            if (scanOffset == length)
                finishIndex();
        }
    }
/** lineStart дочитывает индекс лишь до нужной строки и возвращает длину для позиций за концом. */
    uint64_t lineStart(uint64_t line) {
        scan(0, line, true);
        return line >= lines ? length : word(UE_LEX_LINES, line, 8);
    }
/** value читает state/fold строки, включая разрешённую dummy запись и defaults вне диапазона. */
    int value(uint32_t stream, Sci_Position line) {
        if (line < 0)
            return stream == UE_LEX_FOLDS ? 0x400 : 0;
        scan(0, uint64_t(line), true);
        if (uint64_t(line) > lines)
            return stream == UE_LEX_FOLDS ? 0x400 : 0;
        return int(int32_t(uint32_t(word(stream, uint64_t(line), 4))));
    }
/** setValue проверяет строку и возвращает прежний state/fold перед заменой. */
    int setValue(uint32_t stream, Sci_Position line, int value) {
        if (line < 0)
            fail(UE_LEX_INVALID);
        scan(0, uint64_t(line), true);
        if (uint64_t(line) > lines)
            fail(UE_LEX_INVALID);
        const int previous = int(int32_t(uint32_t(word(stream, uint64_t(line), 4))));
        word(stream, uint64_t(line), uint32_t(value), 4);
        return previous;
    }
};

PagedDocument::PagedDocument(PagedIO &io, uint64_t length, uint64_t budget, uint32_t page)
    : state_(std::make_unique<State>(io, length, budget, page)) {}
PagedDocument::~PagedDocument() = default;
ue_lex_status PagedDocument::status() const noexcept {
    return state_->failure;
}
CacheStats PagedDocument::stats() const noexcept {
    return state_->statistics;
}
uint64_t PagedDocument::lineCount() {
    state_->scan(state_->length, 0, false);
    return state_->lines;
}
void PagedDocument::finish() {
    state_->scan(state_->length, 0, false);
    for (auto &entry : state_->cache)
        state_->flush(entry.first, entry.second);
    state_->check();
}
int SCI_METHOD PagedDocument::Version() const {
    return Scintilla::dvRelease4;
}
void SCI_METHOD PagedDocument::SetErrorStatus(int status) {
    if (status)
        state_->fail(UE_LEX_FAILURE);
}
Sci_Position SCI_METHOD PagedDocument::Length() const {
    return Sci_Position(state_->length);
}
void SCI_METHOD PagedDocument::GetCharRange(char *buffer, Sci_Position position, Sci_Position length) const {
    if (position < 0 || length < 0)
        state_->fail(UE_LEX_INVALID);
    state_->read(UE_LEX_SOURCE, uint64_t(position), reinterpret_cast<uint8_t *>(buffer), uint64_t(length));
}
char SCI_METHOD PagedDocument::StyleAt(Sci_Position position) const {
    if (position < 0 || uint64_t(position) >= state_->length)
        return 0;
    uint8_t value = 0;
    state_->read(UE_LEX_STYLES, uint64_t(position), &value, 1);
    return char(value);
}
Sci_Position SCI_METHOD PagedDocument::LineFromPosition(Sci_Position position) const {
    if (position < 0)
        return 0;
    const auto at = std::min(uint64_t(position), state_->length);
    state_->scan(at, 0, false);
    uint64_t low = 0, high = state_->lines;
    while (low + 1 < high) {
        const auto middle = low + (high - low) / 2;
        if (state_->word(UE_LEX_LINES, middle, 8) <= at)
            low = middle;
        else
            high = middle;
    }
    return Sci_Position(low);
}
Sci_Position SCI_METHOD PagedDocument::LineStart(Sci_Position line) const {
    return line < 0 ? 0 : Sci_Position(state_->lineStart(uint64_t(line)));
}
int SCI_METHOD PagedDocument::GetLevel(Sci_Position line) const {
    return state_->value(UE_LEX_FOLDS, line);
}
int SCI_METHOD PagedDocument::SetLevel(Sci_Position line, int value) {
    return state_->setValue(UE_LEX_FOLDS, line, value);
}
int SCI_METHOD PagedDocument::GetLineState(Sci_Position line) const {
    return state_->value(UE_LEX_STATES, line);
}
int SCI_METHOD PagedDocument::SetLineState(Sci_Position line, int value) {
    return state_->setValue(UE_LEX_STATES, line, value);
}
void SCI_METHOD PagedDocument::StartStyling(Sci_Position position) {
    state_->check();
    if (position < 0 || uint64_t(position) > state_->length)
        state_->fail(UE_LEX_INVALID);
    state_->styled = uint64_t(position);
}
bool SCI_METHOD PagedDocument::SetStyleFor(Sci_Position length, char style) {
    if (length < 0 || uint64_t(length) > state_->length - state_->styled)
        state_->fail(UE_LEX_INVALID);
    uint64_t remaining = uint64_t(length);
    std::fill(state_->work.begin(), state_->work.end(), uint8_t(style));
    while (remaining) {
        const auto count = std::min<uint64_t>(remaining, state_->work.size());
        state_->write(UE_LEX_STYLES, state_->styled, state_->work.data(), count);
        state_->styled += count;
        remaining -= count;
    }
    return true;
}
bool SCI_METHOD PagedDocument::SetStyles(Sci_Position length, const char *styles) {
    if (length < 0 || uint64_t(length) > state_->length - state_->styled)
        state_->fail(UE_LEX_INVALID);
    state_->write(UE_LEX_STYLES, state_->styled, reinterpret_cast<const uint8_t *>(styles), uint64_t(length));
    state_->styled += uint64_t(length);
    return true;
}
void SCI_METHOD PagedDocument::DecorationSetCurrentIndicator(int) {
}
void SCI_METHOD PagedDocument::DecorationFillRange(Sci_Position, int value, Sci_Position) {
    // LexerPython::Lex очищает индикатор до length+1 (StyleContext::endPos),
    // даже при tab.timmy.whinge.level=0; индикаторы здесь не хранятся.
    if (value)
        state_->fail(UE_LEX_UNSUPPORTED);

}
void SCI_METHOD PagedDocument::ChangeLexerState(Sci_Position start, Sci_Position end) {
    if (start < 0 || end < start || uint64_t(end) > state_->length)
        state_->fail(UE_LEX_INVALID);
    if (!state_->changed) {
        state_->changedStart = uint64_t(start);
        state_->changedEnd = uint64_t(end);
        state_->changed = true;
    } else {
        state_->changedStart = std::min(state_->changedStart, uint64_t(start));
        state_->changedEnd = std::max(state_->changedEnd, uint64_t(end));
    }
}
int SCI_METHOD PagedDocument::CodePage() const {
    return 65001;
}
bool SCI_METHOD PagedDocument::IsDBCSLeadByte(char) const {
    return false;
}
const char *SCI_METHOD PagedDocument::BufferPointer() {
    if (state_->failure == UE_LEX_OK)
        state_->failure = UE_LEX_NEEDS_CONTIGUOUS;
    return nullptr;
}
int SCI_METHOD PagedDocument::GetLineIndentation(Sci_Position line) {
    auto position = LineStart(line);
    const auto end = LineEnd(line);
    int indentation = 0;
    while (position < end) {
        const auto ch = state_->byte(uint64_t(position++));
        if (ch != ' ' && ch != '\t')
            break;
        if (indentation > std::numeric_limits<int>::max() - 8)
            state_->fail(UE_LEX_RESOURCE);
        indentation = ch == ' ' ? indentation + 1 : indentation + 8 - indentation % 8;
    }
    return indentation;
}
Sci_Position SCI_METHOD PagedDocument::LineEnd(Sci_Position line) const {
    if (line < 0)
        return 0;
    const auto start = state_->lineStart(uint64_t(line));
    auto end = state_->lineStart(uint64_t(line) + 1);
    if (end > start && state_->byte(end - 1) == '\n') {
        --end;
        if (end > start && state_->byte(end - 1) == '\r')
            --end;
    } else if (end > start && state_->byte(end - 1) == '\r')
        --end;
    return Sci_Position(end);
}
Sci_Position SCI_METHOD PagedDocument::GetRelativePosition(Sci_Position start, Sci_Position offset) const {
    if (start < 0 || uint64_t(start) > state_->length)
        return -1;
    auto position = start;
    // Шаг назад повторяет Document::NextPosition(pos, -1) (Document.cxx:921-934): байт
    // продолжения вне корректного символа — отдельная позиция, как недопустимый байт.
    while (offset < 0) {
        if (position <= 0)
            return -1;
        --position;
        uint64_t character = 0;
        if (utf8IsTrailByte(state_->byte(uint64_t(position))) &&
            state_->inGoodUTF8(uint64_t(position), character))
            position = Sci_Position(character);
        ++offset;
    }
    while (offset > 0) {
        if (uint64_t(position) >= state_->length)
            return -1;
        Sci_Position width = 0;
        GetCharacterAndWidth(position, &width);
        position += width;
        --offset;
    }
    return position;
}
int SCI_METHOD PagedDocument::GetCharacterAndWidth(Sci_Position position, Sci_Position *width) const {
    if (position < 0 || uint64_t(position) >= state_->length) {
        if (width)
            *width = 1;
        return 0;
    }
    // Повторяет Document::GetCharacterAndWidth (Document.cxx:1085-1118): недопустимая
    // последовательность — одиночный байт со значением 0xDC80 + ведущий байт, поэтому
    // лексер видит те же символы и ширины, что и в эталонной Scintilla.
    std::array<uint8_t, 4> bytes{};
    const int size = state_->charBytes(uint64_t(position), bytes);
    const auto lead = bytes[0];
    int value = lead, bytesInCharacter = 1;
    if (lead >= 0x80) {
        const int status = utf8Classify(bytes.data(), size_t(size));
        if (status & utf8MaskInvalid)
            value = 0xdc80 + lead;
        else {
            bytesInCharacter = status & utf8MaskWidth;
            value = lead & (0xff >> (bytesInCharacter + 1));
            for (int index = 1; index < bytesInCharacter; ++index)
                value = (value << 6) | (bytes[size_t(index)] & 0x3f);
        }
    }
    if (width)
        *width = Sci_Position(bytesInCharacter);
    return value;
}
} // namespace uniedit::lex
