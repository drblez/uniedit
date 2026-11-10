#include "search_transfer.h"
#include "search_dialog.h"
#include <QJsonDocument>
#include <QStringDecoder>
#include <QWidget>

namespace uniedit {
SearchTransfer::SearchTransfer(QWidget *parent, NativeEventSink sink)
    : QObject(parent), sink_(std::move(sink)) {
    retry_.setInterval(25);
    QObject::connect(&retry_, &QTimer::timeout, this, [this] { flush(); }); retry_.start();
}
void SearchTransfer::stage(uint64_t kind, uint64_t upper) {
    event_ = {}; event_.size = sizeof(event_); event_.major = UE_ABI_MAJOR;
    event_.kind = UE_EVENT_SEARCH_QUERY; event_.request_id = binding_.request_id;
    event_.view_handle = binding_.view_handle; event_.document_id = binding_.document_id;
    event_.revision = binding_.expected_revision; event_.window_generation = binding_.window_generation;
    event_.arg0 = kind; event_.arg1 = upper; pending_ = true; flush();
}
void SearchTransfer::flush() { if (pending_ && sink_(event_) == UE_OK) pending_ = false; }
ue_status SearchTransfer::open(const ue_request &request, bool current, bool opened) {
    if (dialog_ || pending_) return UE_BUSY;
    if (request.arg0 > 10 || (request.arg0 >= 2 && request.arg0!=9 && !current) || request.arg1 || request.payload_handle) return UE_INVALID;
    binding_ = request; cancelled_ = false; metadata_.clear();
    dialog_ = new SearchDialog(current || request.arg0==9, opened, request.arg0 == 1, static_cast<QWidget *>(parent()),request.arg0==2||request.arg0==10);
    if (request.arg0 == 3 || request.arg0 == 4) dialog_->filterMode(request.arg0 == 4);
    if (request.arg0==5||request.arg0==6) dialog_->jsonMode(request.arg0 == 5);
    if(request.arg0==10)dialog_->xpathMode();
    // setTitle меняет строку 1 панели вместе с windowTitle.
    if(request.arg0==9){dialog_->jsonMode(false);dialog_->setTitle(QStringLiteral("Фильтр готовой выдачи"));}
    if (request.arg0==7||request.arg0==8) dialog_->xmlMode(request.arg0==8);
    dialog_->prepareHandler([this](uint64_t upper) { stage(1, upper); return UE_OK; });
    QObject::connect(dialog_, &QDialog::rejected, this, [this] {
        if (!disposing_) { cancelled_ = true; stage(0, 0); }
    });
    dialog_->open();
    return UE_OK;
}
ue_status SearchTransfer::grant(uint64_t token, uint64_t credit, ue_event &reply) {
    if (!dialog_ || token != binding_.request_id || cancelled_) return UE_STALE_HANDLE;
    if (!metadata_.isEmpty()) return ue_payload_create(reinterpret_cast<const uint8_t *>(metadata_.constData()), uint64_t(metadata_.size()), &reply.payload_handle);
    QJsonObject metadata;
    const auto status = dialog_->grant(credit, metadata);
    if (status != UE_OK) return status;
    const auto bytes = QJsonDocument(metadata).toJson(QJsonDocument::Compact);
    if (bytes.size() > UE_MAX_PAYLOAD_BYTES) { dialog_->retry(QStringLiteral("Недостаточно ресурса для параметров поиска.")); return UE_RESOURCE; }
    metadata_ = bytes;
    return ue_payload_create(reinterpret_cast<const uint8_t *>(metadata_.constData()), uint64_t(metadata_.size()), &reply.payload_handle);
}
ue_status SearchTransfer::read(uint64_t token, uint64_t offset, ue_event &reply, bool replacement) {
    if (!dialog_ || token != binding_.request_id || cancelled_) return UE_STALE_HANDLE;
    QByteArray bytes; uint64_t next = 0; bool done = false;
    const auto status = dialog_->read(offset, bytes, next, done,replacement);
    if (status != UE_OK) return status;
    if (!bytes.isEmpty()) {
        const auto payload = ue_payload_create(reinterpret_cast<const uint8_t *>(bytes.constData()), uint64_t(bytes.size()), &reply.payload_handle);
        if (payload != UE_OK) return payload;
    }
    reply.arg0 = next; reply.arg1 = done ? 1 : 0;
    return UE_OK;
}
ue_status SearchTransfer::resolve(uint64_t token, uint64_t decision, const QByteArray &message) {
    if (!dialog_ || token != binding_.request_id) return UE_STALE_HANDLE;
    if (decision > 2 || (decision != 1 && !message.isEmpty())) return UE_INVALID;
    if (decision == 1) {
        if (cancelled_) return UE_STALE_HANDLE;
        QStringDecoder decoder(QStringDecoder::Utf8, QStringConverter::Flag::Stateless);
        QString text = decoder(message);
        if (decoder.hasError() || text.contains(QChar(0))) return UE_INVALID;
        pending_ = false; metadata_.clear(); dialog_->retry(text); return UE_OK;
    }
    pending_ = false; disposing_ = true;
    dialog_->reject(); dialog_->deleteLater(); dialog_.clear();
    disposing_ = false; binding_ = {}; metadata_.clear();
    return UE_OK;
}
} // namespace uniedit
