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
    return document_.inputEnabled && !document_.loading && !document_.failedProjection &&
           !document_.pendingSeq && !capturing_ && !producing_ &&
           (!channel_.editAvailable || channel_.editAvailable());
}
bool EditEvents::acquire(size_t count) {
    if (!ready() || document_.lastNativeSeq == std::numeric_limits<uint64_t>::max())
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
    failure_ = UE_OK;
    hasRange_ = false;
    insertion_.clear();
    offset_ = 0;
    sourceOffset_ = 0;
    selectionSerial_ = document_.selectionSerial;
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
bool EditEvents::beginCapture() {
    if (!acquire(3))
        return false;
    // Аллокация metadata до предварительной native мутации.
    document_.pendingSeq = ++document_.lastNativeSeq;
    document_.provisionalEdit = false;
    start_ = end_ = 0;
    origin_ = 1;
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
            if (hasRange_ || !insertion_.isEmpty() ||
                size > std::numeric_limits<uint64_t>::max() - pos)
                return UE_INVALID;
            start_ = pos;
            end_ = pos + size;
            hasRange_ = true;
        } else {
            if (size != uint64_t(text.size()) ||
                size > UE_MAX_PAYLOAD_BYTES - uint64_t(insertion_.size()))
                return UE_RESOURCE;
            if (!hasRange_) {
                start_ = end_ = pos;
                hasRange_ = true;
            }
            if (pos != start_ + uint64_t(insertion_.size()))
                return UE_INVALID;
            // Signal использует QByteArray::fromRawData; append делает deep copy.
            insertion_.append(text.constData(), text.size());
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
    if (!hasRange_ && failure_ == UE_OK) {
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
        begin.arg1 = origin_;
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
    insertion_.clear();
    complete(result);
}
bool EditEvents::proposeText(QString text, uint32_t origin) {
    if (ready() && text.isEmpty() &&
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
    // QString implicit sharing владеет данными; borrowed IME/mime pointers не живут дальше вызова.
    source_ = std::move(text);
    producing_ = true;
    timer_.start();
    pump();
    return true;
}
void EditEvents::pump() noexcept {
    if (!producing_ || awaitingData_)
        return;
    const auto result = guarded([&]() -> ue_status {
        if (sourceOffset_ == source_.size()) {
            complete(UE_OK);
            return UE_OK;
        }
        // ≤3 байт на UTF-16 unit; surrogate pair не разрывается.
        auto count = std::min<qsizetype>(UE_MAX_PAYLOAD_BYTES / 3, source_.size() - sourceOffset_);
        if (sourceOffset_ + count < source_.size() &&
            source_[sourceOffset_ + count - 1].isHighSurrogate())
            --count;
        const auto part = QStringView(source_).mid(sourceOffset_, count);
        for (qsizetype index = 0; index < count; ++index) {
            if (part[index].isHighSurrogate()) {
                if (++index >= count || !part[index].isLowSurrogate())
                    return UE_INVALID;
            } else if (part[index].isLowSurrogate())
                return UE_INVALID;
        }
        const auto bytes = part.toUtf8();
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
        sourceOffset_ += count;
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
    timer_.stop();
    producing_ = false;
    awaitingData_ = false;
    source_.clear();
    insertion_.clear();
    release(reserved_);
    document_.inputEnabled = false;
    if (editCredit_ && channel_.releaseEdit)
        channel_.releaseEdit();
    editCredit_ = false;
}
} // namespace uniedit
