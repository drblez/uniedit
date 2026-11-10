#include "results_model.h"
#include "byte_display.h"
#include <QFont>
#include <QStringDecoder>
#include <QtEndian>
#include <algorithm>
#include <limits>

namespace uniedit {
namespace {
/** Ограничения окна/cache/порции, а не полного набора результатов. */
constexpr uint64_t windowRows = 4096, pageRows = 128, cacheBudget = 1 << 20;
/** Читает LE поле только после внешней проверки длины header. */
uint64_t u64(const char *p) { return qFromLittleEndian<uint64_t>(p); }
/** Читает LE uint32 без невыравненного pointer cast. */
uint32_t u32(const char *p) { return qFromLittleEndian<uint32_t>(p); }
/** Проверяет полный UTF-8 fragment, включая незавершённый последний символ. */
bool text(const QByteArray &bytes, QString &out, bool nul) {
    QStringDecoder decoder(QStringDecoder::Utf8, QStringConverter::Flag::Stateless);
    QString value = decoder(bytes);
    if (decoder.hasError() || (nul && value.contains(QChar(0)))) return false;
    out = std::move(value);
    return true;
}
/** Проверяет границу единицы preview по правилам Go: недопустимый байт — отдельная
 * единица, поэтому граница возможна и перед байтом продолжения; end == size допустим. */
bool boundary(const QByteArray &bytes, uint32_t at) {
    return at <= uint64_t(bytes.size()) && unitStart(bytes, int(at)) == int(at);
}
} // namespace

ue_status decodeResultsState(const QByteArray &payload, ResultsState &state) {
    if (payload.size() < 64 || payload.size() > UE_MAX_PAYLOAD_BYTES || qFromLittleEndian<uint16_t>(payload.constData()) != 1)
        return UE_INVALID;
    const auto *p = payload.constData();
    const auto size = u32(p + 4);
    ResultsState next;
    next.completeness = uint8_t(p[2]); next.actuality = uint8_t(p[3]);
    next.id = u64(p + 8); next.generation = u64(p + 16);
    next.rows = u64(p + 24); next.matches = u64(p + 32);
    next.sources = u64(p + 40); next.skips = u64(p + 48); next.sequence = u64(p + 56);
    if (!next.id || !next.generation || !next.sequence || next.completeness < 1 ||
        next.completeness > 6 || (next.completeness == 3 && next.skips) || next.actuality < 1 || next.actuality > 2 || !size ||
        uint64_t(size) != uint64_t(payload.size() - 64) ||
        !text(payload.mid(64), next.title, true)) return UE_INVALID;
    state = std::move(next);
    return UE_OK;
}

ResultsModel::ResultsModel(NativeEventSink sink, QObject *parent)
    : QAbstractTableModel(parent), sink_(std::move(sink)) {
    retry_.setInterval(25);
    QObject::connect(&retry_, &QTimer::timeout, this, [this] { sendPending(); });
    retry_.start();
}
int ResultsModel::rowCount(const QModelIndex &parent) const {
    return parent.isValid() || first_ >= state_.rows ? 0 : int(std::min(windowRows, state_.rows - first_));
}
int ResultsModel::columnCount(const QModelIndex &parent) const { return parent.isValid() ? 0 : 3; }
const ResultsModel::Row *ResultsModel::find(uint64_t ordinal) const {
    auto it = pages_.upper_bound(ordinal);
    if (it == pages_.begin()) return nullptr;
    --it;
    return ordinal - it->first < it->second.rows.size() ? &it->second.rows[size_t(ordinal - it->first)] : nullptr;
}
void ResultsModel::sendPending() const {
    if (!pending_ || sent_ || !state_.id) return;
    const auto target = nextWindow_ ? *nextWindow_ : first_;
    if (*pending_ < target || *pending_ >= state_.rows || *pending_ - target >= windowRows) return;
    ue_event event{};
    event.size = sizeof(event); event.major = UE_ABI_MAJOR; event.kind = UE_EVENT_RESULTS;
    event.document_id = state_.id; event.revision = state_.generation;
    event.window_generation = state_.sequence; event.arg0 = UE_RESULTS_PAGE;
    event.arg1 = *pending_;
    event.request_id = std::min({pageRows, state_.rows - *pending_, windowRows - (*pending_ - target)});
    if (sink_(event) == UE_OK) sent_ = true;
}
void ResultsModel::request(uint64_t first) const {
    if (pending_) return;
    pending_ = first; sent_ = false; sendPending();
}
QVariant ResultsModel::data(const QModelIndex &index, int role) const {
    if (!index.isValid() || index.row() < 0 || index.row() >= rowCount() || index.column() < 0 || index.column() >= 3)
        return {};
    const auto ordinal = first_ + uint64_t(index.row());
    if (role == Qt::UserRole) return QVariant::fromValue<qulonglong>(ordinal);
    const auto *row = find(ordinal);
    if (!row) { request(ordinal); return {}; }
    const auto *previous = ordinal ? find(ordinal - 1) : nullptr;
    const bool group = !previous || previous->source != row->source;
    if (role == Qt::FontRole && index.column() == 0 && group) { QFont font; font.setBold(true); return font; }
    if (role == Qt::ToolTipRole) return row->sourceName + QStringLiteral(" : ") + QString::number(row->line);
    if (role != Qt::DisplayRole) return {};
    if (index.column() == 0) return group ? row->sourceName : QString();
    if (index.column() == 1) return QString::number(row->line);
    return row->text + (row->truncated ? QStringLiteral("…") : QString());
}
QVariant ResultsModel::headerData(int section, Qt::Orientation orientation, int role) const {
    if (orientation != Qt::Horizontal || role != Qt::DisplayRole) return {};
    if (section == 0) return QStringLiteral("Источник");
    if (section == 1) return QStringLiteral("Строка");
    return section == 2 ? QVariant(QStringLiteral("Совпадения")) : QVariant();
}
ue_status ResultsModel::applyState(const ResultsState &state) {
    if (!state.id || !state.generation || !state.sequence || state.completeness < 1 ||
        state.completeness > 6 || state.actuality < 1 || state.actuality > 2) return UE_INVALID;
    if (state_.id && (state.id != state_.id || state.generation != state_.generation ||
        state.sequence < state_.sequence || state.rows < state_.rows || state.matches < state_.matches))
        return UE_STALE_REVISION;
    if (state_.id && state.sequence == state_.sequence && (state.rows != state_.rows ||
        state.matches != state_.matches || state.sources != state_.sources || state.skips != state_.skips ||
        state.completeness != state_.completeness || state.actuality != state_.actuality || state.title != state_.title))
        return UE_STALE_REVISION;
    const auto before = rowCount();
    const auto after = first_ >= state.rows ? 0 : int(std::min(windowRows, state.rows - first_));
    if (after > before) beginInsertRows({}, before, after - 1);
    const bool sequenceChanged = state.sequence != state_.sequence;
    if (sequenceChanged) { pending_.reset(); sent_ = false; }
    state_ = state;
    if (after > before) endInsertRows();
    else if (sequenceChanged && after) emit dataChanged(index(0, 0), index(after - 1, 2));
    if (nextWindow_) request(*nextWindow_);
    return UE_OK;
}
void ResultsModel::requestWindow(uint64_t first) {
    if (first >= state_.rows) return;
    if (first == first_) { nextWindow_.reset(); pending_.reset(); sent_ = false; return; }
    nextWindow_ = first;
    pending_ = first; sent_ = false; sendPending();
}
ue_status ResultsModel::applyPage(const QByteArray &payload) {
    if (payload.size() < 48 || payload.size() > UE_MAX_PAYLOAD_BYTES || qFromLittleEndian<uint16_t>(payload.constData()) != 1)
        return UE_INVALID;
    const char *p = payload.constData();
    for (int i = 2; i < 8; ++i) if (p[i]) return UE_INVALID;
    if (u64(p + 8) != state_.id || u64(p + 16) != state_.generation || u64(p + 24) != state_.sequence)
        return UE_STALE_REVISION;
    const auto first = u64(p + 32);
    const auto count = u32(p + 40);
    const auto target = nextWindow_ ? *nextWindow_ : first_;
    if (nextWindow_ && first != *nextWindow_) return UE_STALE_REVISION;
    if (u32(p + 44) || !count || count > pageRows || first < target || first >= state_.rows ||
        first - target >= windowRows || count > state_.rows - first || count > windowRows - (first - target))
        return UE_INVALID;
    Page page;
    page.rows.reserve(count);
    qsizetype cursor = 48;
    for (uint32_t i = 0; i < count; ++i) {
        if (payload.size() - cursor < 48) return UE_INVALID;
        const auto *h = payload.constData() + cursor;
        Row row;
        row.ordinal = u64(h); row.source = u64(h + 8); row.line = u64(h + 16); row.matches = u64(h + 24);
        const auto bytes = u32(h + 32), name = u32(h + 36), spans = u32(h + 40), flags = u32(h + 44);
        cursor += 48;
        const auto length = uint64_t(bytes) + name + uint64_t(spans) * 8;
        if (row.ordinal != first + i || !row.source || !row.line || !row.matches || !name ||
            bytes > 512 || spans > row.matches || spans > bytes + 1 || flags > 1 ||
            length > uint64_t(payload.size() - cursor)) return UE_INVALID;
        if (!text(payload.mid(cursor, name), row.sourceName, true)) return UE_INVALID;
        cursor += name;
        const auto preview = payload.mid(cursor, bytes);
        // Preview — байты проекции строки без замены на U+FFFD: экранный текст с
        // мнемониками и блоками xHH строит byte_display, как Scintilla в редакторе.
        auto shown = displayBytes(preview);
        row.text = std::move(shown.text);
        row.blobs = std::move(shown.blobs);
        cursor += bytes;
        uint32_t previous = 0;
        for (uint32_t j = 0; j < spans; ++j) {
            const auto start = u32(payload.constData() + cursor), end = u32(payload.constData() + cursor + 4);
            cursor += 8;
            if (start < previous || end < start || !boundary(preview, start) || !boundary(preview, end)) return UE_INVALID;
            row.spans.append({shown.utf16[start], shown.utf16[end]});
            previous = start;
        }
        row.truncated = flags != 0;
        // Запас учитывает std::map/list/QString headers и фактические capacities.
        page.cost += 256 + uint64_t(row.sourceName.capacity() + row.text.capacity()) * 2 +
                     uint64_t(row.spans.capacity() + row.blobs.capacity()) * sizeof(QPair<int, int>);
        page.rows.push_back(std::move(row));
    }
    if (cursor != payload.size()) return UE_INVALID;
    page.cost += 256 + uint64_t(page.rows.capacity()) * sizeof(Row);
    if (page.cost > cacheBudget) return UE_RESOURCE;
    // Узлы map/list аллоцируются до BeginResetModel/изменения прежнего cache.
    // Перенос node/splice ниже не выделяет память и сохраняет атомарность swap.
    const auto cost = page.cost;
    std::map<uint64_t, Page> prepared;
    prepared.emplace(first, std::move(page));
    auto node = prepared.extract(prepared.begin());
    std::list<uint64_t> key{first};
    const bool swap = nextWindow_.has_value();
    if (swap) {
        beginResetModel(); first_ = *nextWindow_; nextWindow_.reset();
        pages_.clear(); fifo_.clear(); cacheBytes_ = 0;
    }
    if (auto old = pages_.find(first); old != pages_.end()) {
        cacheBytes_ -= old->second.cost; pages_.erase(old); fifo_.remove(first);
    }
    while (cacheBytes_ + cost > cacheBudget && !fifo_.empty()) {
        const auto key = fifo_.front(); fifo_.pop_front();
        cacheBytes_ -= pages_.at(key).cost; pages_.erase(key);
    }
    cacheBytes_ += cost; pages_.insert(std::move(node)); fifo_.splice(fifo_.end(), key);
    if (pending_ && *pending_ == first) { pending_.reset(); sent_ = false; }
    if (swap) endResetModel();
    else emit dataChanged(index(int(first - first_), 0), index(int(first - first_ + count - 1), 2));
    return UE_OK;
}
QList<QPair<int, int>> ResultsModel::highlights(const QModelIndex &index) const {
    const auto *row = index.row() >= 0 && index.row() < rowCount() ? find(first_ + uint64_t(index.row())) : nullptr;
    return row ? row->spans : QList<QPair<int, int>>();
}
QList<QPair<int, int>> ResultsModel::blobs(const QModelIndex &index) const {
    const auto *row = index.row() >= 0 && index.row() < rowCount() ? find(first_ + uint64_t(index.row())) : nullptr;
    return row ? row->blobs : QList<QPair<int, int>>();
}
} // namespace uniedit
