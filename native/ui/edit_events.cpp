#include "edit_events.h"
#include "bridge_internal.h"
#include <QtEndian>
#include <limits>

namespace uniedit {
EditEvents::EditEvents(ScintillaEditBase *editor, NativeDocument &document,
                       NativeEventChannel channel)
    : QObject(editor), document_(document), editor_(editor), channel_(std::move(channel)) {
    QObject::connect(editor, &ScintillaEditBase::modified, this,
                     [this](Scintilla::ModificationFlags type, Scintilla::Position position,
                            Scintilla::Position length, Scintilla::Position, const QByteArray &text,
                            Scintilla::Position, Scintilla::FoldLevel,
                            Scintilla::FoldLevel) { modified(type, position, length, text); });
    timer_.setInterval(10);
    QObject::connect(&timer_, &QTimer::timeout, this, [this] { pump(); });
}
EditEvents::~EditEvents() {
    timer_.stop();
    release(reserved_);
    if (metadata_)
        ue_payload_free(metadata_);
    if (editCredit_ && channel_.releaseEdit)
        channel_.releaseEdit();
}
bool EditEvents::ready() const {
    return canDispatch() && !previewActive_;
}
bool EditEvents::canDispatch() const {
    return document_.inputEnabled && !document_.loading && !document_.failedProjection &&
           !document_.pendingSeq && !capturing_ && !producing_ &&
           (!channel_.editAvailable || channel_.editAvailable());
}
bool EditEvents::acquire(size_t count, bool preserve) {
    if (!(preserve ? canDispatch() : ready()) || document_.lastNativeSeq == std::numeric_limits<uint64_t>::max())
        return false;
    if (channel_.tryAcquireEdit && !channel_.tryAcquireEdit())
        return false;
    if (channel_.reserve(count) != UE_OK) {
        if (channel_.releaseEdit)
            channel_.releaseEdit();
        return false;
    }
    editCredit_ = true;
    reserved_ = count;
    if (!preserve) {
        failure_ = UE_OK;
        hasRange_ = false;
        insertion_.clear();
        offset_ = 0;
        sourceOffset_ = 0;
        selectionSerial_ = document_.selectionSerial;
    }
    return true;
}
void EditEvents::release(size_t count) noexcept {
    if (!count)
        return;
    channel_.release(count);
    reserved_ -= count;
}
ue_event EditEvents::makeEvent(uint32_t kind) const {
    ue_event result{};
    result.kind = kind;
    result.view_handle = document_.handle;
    result.document_id = document_.documentID;
    result.revision = document_.projectedRevision;
    result.window_generation = document_.windowGeneration;
    result.arg0 = document_.pendingSeq;
    result.request_id = selectionSerial_;
    return result;
}
bool EditEvents::publish(ue_event value) {
    if (!reserved_)
        return false;
    const auto status = channel_.publishReserved(value);
    // publishReserved всегда потребляет один ранее выданный кредит.
    --reserved_;
    if (status != UE_OK) {
        if (value.payload_handle)
            ue_payload_free(value.payload_handle);
        document_.failedProjection = true;
        document_.inputEnabled = false;
        return false;
    }
    return true;
}
bool EditEvents::makeMetadata() {
    uint8_t bytes[24]{};
    qToLittleEndian<quint64>(start_, bytes);
    qToLittleEndian<quint64>(end_, bytes + 8);
    qToLittleEndian<quint64>(document_.pendingSeq, bytes + 16);
    return ue_payload_create(bytes, sizeof(bytes), &metadata_) == UE_OK;
}
bool EditEvents::beginCapture(uint32_t origin) {
    if (!acquire(3))
        return false;
    // Аллокация metadata до предварительной native мутации.
    document_.pendingSeq = ++document_.lastNativeSeq;
    afterAck_ = false;
    document_.provisionalEdit = false;
    start_ = end_ = 0;
    origin_ = origin;
    if (!makeMetadata()) {
        --document_.lastNativeSeq;
        document_.pendingSeq = 0;
        release(reserved_);
        if (editCredit_ && channel_.releaseEdit)
            channel_.releaseEdit();
        editCredit_ = false;
        return false;
    }
    capturing_ = true;
    editor_->send(SCI_SETREADONLY, false);
    return true;
}
bool EditEvents::beginPreview(uint32_t origin, size_t upper) {
    const bool allowed = document_.pendingSeq ? document_.provisionalEdit : afterAck_;
    if (!document_.inputPermitted || !allowed ||
        document_.loading || document_.failedProjection || capturing_ || producing_ ||
        upper > UE_MAX_PAYLOAD_BYTES - previewUpper_ || (previewActive_ && failure_ != UE_OK))
        return false;
    if (!previewActive_) {
        hasRange_ = false;
        insertion_.clear();
        start_ = end_ = offset_ = 0;
        origin_ = origin;
        selectionSerial_ = document_.selectionSerial;
        failure_ = UE_OK;
        previewActive_ = true;
    }
    previewUpper_ += upper;
    previewing_ = capturing_ = true;
    editor_->send(SCI_SETREADONLY, false);
    return true;
}
bool EditEvents::flushPreview() {
    if (!previewActive_ || !acquire(3, true))
        return false;
    document_.pendingSeq = ++document_.lastNativeSeq;
    afterAck_ = false;
    document_.provisionalEdit = false;
    // При отказе allocation ещё нет публикации: preview остаётся owned и
    // повтор допуска не применяет его клавиши к Scintilla второй раз.
    if (!makeMetadata()) {
        --document_.lastNativeSeq;
        document_.pendingSeq = 0;
        release(reserved_);
        if (editCredit_ && channel_.releaseEdit) channel_.releaseEdit();
        editCredit_ = false;
        return false;
    }
    previewActive_ = false;
    previewUpper_ = 0;
    capturing_ = true;
    finishCapture();
    return true;
}
void EditEvents::modified(Scintilla::ModificationFlags type, Scintilla::Position position,
                          Scintilla::Position length, const QByteArray &text) noexcept {
    if (document_.programmatic)
        return;
    const int bits = int(type);
    if (!(bits & (SC_MOD_INSERTTEXT | SC_MOD_DELETETEXT)))
        return;
    if (!capturing_) {
        document_.failedProjection = true;
        document_.inputEnabled = false;
        return;
    }
    const auto status = guarded([&]() -> ue_status {
        if (position < 0 || length < 0)
            return UE_INVALID;
        const auto pos = uint64_t(position), size = uint64_t(length);
        if (bits & SC_MOD_DELETETEXT) {
            if (size > std::numeric_limits<uint64_t>::max() - pos)
                return UE_INVALID;
            if (!hasRange_) {
                start_ = pos;
                end_ = pos + size;
                hasRange_ = true;
            } else {
                // Соседние накопленные клавиши образуют одну замену исходного
                // диапазона. Backspace может удалить вставленное, а затем
                // расширить диапазон влево; Delete — вправо. Несвязные правки
                // не объединяются и требуют обычной сверки с Go root.
                const auto finish = pos + size;
                const auto insertedEnd = start_ + uint64_t(insertion_.size());
                if (pos > insertedEnd || finish < start_)
                    return UE_INVALID;
                const auto lo = std::max(pos, start_) - start_;
                const auto hi = std::min(finish, insertedEnd) - start_;
                if (hi > lo)
                    insertion_.remove(qsizetype(lo), qsizetype(hi - lo));
                if (finish > insertedEnd) {
                    const auto extra = finish - insertedEnd;
                    if (extra > std::numeric_limits<uint64_t>::max() - end_)
                        return UE_INVALID;
                    end_ += extra;
                }
                start_ = std::min(start_, pos);
            }
        } else {
            if (size != uint64_t(text.size()) ||
                size > UE_MAX_PAYLOAD_BYTES - uint64_t(insertion_.size()))
                return UE_RESOURCE;
            if (!hasRange_) {
                start_ = end_ = pos;
                hasRange_ = true;
            }
            if (pos < start_ || pos > start_ + uint64_t(insertion_.size()))
                return UE_INVALID;
            // Signal использует QByteArray::fromRawData; insert делает deep copy.
            insertion_.insert(qsizetype(pos - start_), text.constData(), text.size());
        }
        return UE_OK;
    });
    if (status != UE_OK)
        failure_ = status;
}
void EditEvents::finishCapture(ue_status outcome) noexcept {
    if (!capturing_)
        return;
    if (outcome != UE_OK)
        failure_ = outcome;
    capturing_ = false;
    editor_->send(SCI_SETREADONLY, true);
    if (previewing_) {
        previewing_ = false;
        return;
    }
    if ((!hasRange_ || (start_ == end_ && insertion_.isEmpty())) && failure_ == UE_OK) {
        ue_payload_free(metadata_);
        metadata_ = 0;
        release(reserved_);
        // Seq назначается только реально произведённому предложению.
        --document_.lastNativeSeq;
        document_.pendingSeq = 0;
        if (editCredit_ && channel_.releaseEdit)
            channel_.releaseEdit();
        editCredit_ = false;
        return;
    }
    const auto result = guarded([&]() -> ue_status {
        ue_payload_free(metadata_);
        metadata_ = 0;
        if (!makeMetadata())
            return UE_RESOURCE;
        auto begin = makeEvent(UE_EVENT_EDIT_BEGIN);
        // Старший бит отмечает предварительную native мутацию независимо от
        // источника: IME тоже подтверждается без замены Scintilla Document.
        begin.arg1 = uint64_t(origin_) | (uint64_t(1) << 32);
        begin.payload_handle = metadata_;
        metadata_ = 0;
        if (!publish(begin))
            return UE_RESOURCE;
        if (failure_ == UE_OK && !insertion_.isEmpty()) {
            ue_handle owned = 0;
            const auto status =
                ue_payload_create(reinterpret_cast<const uint8_t *>(insertion_.constData()),
                                  insertion_.size(), &owned);
            if (status != UE_OK)
                return status;
            auto data = makeEvent(UE_EVENT_EDIT_DATA);
            data.payload_handle = owned;
            if (!publish(data))
                return UE_RESOURCE;
            offset_ = uint64_t(insertion_.size());
        } else
            release(1);
        return failure_;
    });
    document_.provisionalEdit = result == UE_OK;
    inFlightLength_ = uint64_t(editor_->send(SCI_GETLENGTH));
    insertion_.clear();
    complete(result);
}
bool EditEvents::proposeText(QString text, uint32_t origin) {
    const bool empty = text.isEmpty();
    if (!beginProposal(empty, origin))
        return false;
    if (!producing_)
        return true;
    // QString implicit sharing владеет данными; borrowed IME/mime pointers не живут дальше вызова.
    source_ = std::move(text);
    rawSource_ = false;
    pump();
    return true;
}
bool EditEvents::proposeBytes(QByteArray bytes, uint32_t origin) {
    const bool empty = bytes.isEmpty();
    if (!beginProposal(empty, origin))
        return false;
    if (!producing_)
        return true;
    bytes_ = std::move(bytes);
    rawSource_ = true;
    pump();
    return true;
}
bool EditEvents::beginProposal(bool empty, uint32_t origin) {
    if (ready() && empty &&
        editor_->send(SCI_GETSELECTIONSTART) == editor_->send(SCI_GETSELECTIONEND))
        return true;
    if (!acquire(2))
        return false;
    start_ = uint64_t(editor_->send(SCI_GETSELECTIONSTART));
    end_ = uint64_t(editor_->send(SCI_GETSELECTIONEND));
    origin_ = origin;
    document_.pendingSeq = ++document_.lastNativeSeq;
    document_.provisionalEdit = false;
    if (!makeMetadata()) {
        --document_.lastNativeSeq;
        document_.pendingSeq = 0;
        release(reserved_);
        if (editCredit_ && channel_.releaseEdit)
            channel_.releaseEdit();
        editCredit_ = false;
        return false;
    }
    auto begin = makeEvent(UE_EVENT_EDIT_BEGIN);
    begin.arg1 = origin_;
    begin.payload_handle = metadata_;
    metadata_ = 0;
    if (!publish(begin)) {
        release(reserved_);
        return false;
    }
    producing_ = true;
    timer_.start();
    return true;
}
QByteArray EditEvents::nextChunk() {
    if (rawSource_) {
        // Байты проекции передаются как есть: Go восстанавливает исходные единицы,
        // незавершённую последовательность на границе порции переносит Encoder.
        const auto count =
            std::min<qsizetype>(UE_MAX_PAYLOAD_BYTES, bytes_.size() - sourceOffset_);
        auto part = bytes_.mid(sourceOffset_, count);
        sourceOffset_ += count;
        return part;
    }
    // ≤3 байт на UTF-16 unit; surrogate pair не разрывается.
    auto count = std::min<qsizetype>(UE_MAX_PAYLOAD_BYTES / 3, source_.size() - sourceOffset_);
    if (sourceOffset_ + count < source_.size() &&
        source_[sourceOffset_ + count - 1].isHighSurrogate())
        --count;
    const auto part = QStringView(source_).mid(sourceOffset_, count);
    sourceOffset_ += count;
    QByteArray bytes;
    bytes.reserve(count * 3);
    for (qsizetype index = 0; index < count; ++index) {
        char32_t value = part[index].unicode();
        if (part[index].isHighSurrogate() && index + 1 < count && part[index + 1].isLowSurrogate()) {
            value = QChar::surrogateToUcs4(part[index], part[index + 1]);
            ++index;
        }
        // Одиночный суррогат из чужого clipboard записывается тройкой WTF-8, как
        // недопустимая единица UTF-16 в проекции, а не отклоняет вставку.
        if (value < 0x80) {
            bytes.append(char(value));
        } else if (value < 0x800) {
            bytes.append(char(0xc0 | (value >> 6)));
            bytes.append(char(0x80 | (value & 0x3f)));
        } else if (value < 0x10000) {
            bytes.append(char(0xe0 | (value >> 12)));
            bytes.append(char(0x80 | ((value >> 6) & 0x3f)));
            bytes.append(char(0x80 | (value & 0x3f)));
        } else {
            bytes.append(char(0xf0 | (value >> 18)));
            bytes.append(char(0x80 | ((value >> 12) & 0x3f)));
            bytes.append(char(0x80 | ((value >> 6) & 0x3f)));
            bytes.append(char(0x80 | (value & 0x3f)));
        }
    }
    return bytes;
}
void EditEvents::pump() noexcept {
    if (!producing_ || awaitingData_)
        return;
    const auto result = guarded([&]() -> ue_status {
        const auto total = rawSource_ ? bytes_.size() : source_.size();
        if (sourceOffset_ == total) {
            complete(UE_OK);
            return UE_OK;
        }
        // Позиция источника сдвигается только после принятия порции очередью:
        // UE_BUSY повторяет ту же порцию по таймеру.
        const auto before = sourceOffset_;
        const auto bytes = nextChunk();
        const auto next = sourceOffset_;
        sourceOffset_ = before;
        if (uint64_t(bytes.size()) > std::numeric_limits<uint64_t>::max() - offset_)
            return UE_RESOURCE;
        ue_handle owned = 0;
        const auto status = ue_payload_create(reinterpret_cast<const uint8_t *>(bytes.constData()),
                                              bytes.size(), &owned);
        if (status != UE_OK)
            return status;
        auto data = makeEvent(UE_EVENT_EDIT_DATA);
        data.payload_handle = owned;
        data.arg1 = offset_;
        const auto emitted = channel_.sendEvent(data);
        if (emitted != UE_OK) {
            ue_payload_free(owned);
            return emitted;
        }
        offset_ += uint64_t(bytes.size());
        sourceOffset_ = next;
        awaitingData_ = true;
        return UE_OK;
    });
    if (result != UE_OK && result != UE_BUSY)
        complete(result);
}
ue_status EditEvents::dataDone(uint64_t seq, uint64_t offset) {
    if (!producing_ || !awaitingData_ || document_.pendingSeq != seq || offset != offset_)
        return UE_STALE_REVISION;
    awaitingData_ = false;
    pump();
    return UE_OK;
}
void EditEvents::complete(ue_status status) noexcept {
    producing_ = false;
    awaitingData_ = false;
    timer_.stop();
    source_.clear();
    bytes_.clear();
    document_.inputEnabled = false;
    if (status != UE_OK)
        document_.failedProjection = true;
    if (reserved_ > 1)
        release(reserved_ - 1);
    auto end = makeEvent(UE_EVENT_EDIT_END);
    end.status = status;
    end.arg1 = offset_;
    const auto result = guarded([&]() -> ue_status { return publish(end) ? UE_OK : UE_RESOURCE; });
    if (result != UE_OK) {
        document_.failedProjection = true;
        release(reserved_);
    }
}
void EditEvents::abortProduction() noexcept {
    previewActive_ = previewing_ = false;
    previewUpper_ = 0;
    acknowledge();
    afterAck_ = false;
}
void EditEvents::acknowledge() noexcept {
    afterAck_ = true;
    timer_.stop();
    producing_ = false;
    awaitingData_ = false;
    source_.clear();
    bytes_.clear();
    if (!previewActive_)
        insertion_.clear();
    release(reserved_);
    document_.inputEnabled = false;
    if (editCredit_ && channel_.releaseEdit)
        channel_.releaseEdit();
    editCredit_ = false;
}
} // namespace uniedit
