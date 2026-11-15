#include "actions.h"
#include "view_layout.h"
#include "ScintillaEditBase.h"
#include <QApplication>
#include <QClipboard>
#include <QMimeData>
#include <QtEndian>
#include <limits>

namespace uniedit {
ue_status captureEditorState(ScintillaEditBase *editor, ue_handle &payload) {
    if (!editor)
        return UE_STALE_HANDLE;
    // bytes хранит именно offsets UTF-8 текущей проекции. Строка viewport сначала
    // переводится из display-line (с учётом fold) в document-line Scintilla.
    uint8_t bytes[32]{};
    const uint64_t values[] = {uint64_t(editor->send(SCI_GETANCHOR)),
                               uint64_t(editor->send(SCI_GETCURRENTPOS)),
                               editorViewportOffset(editor),
                               uint64_t(editor->send(SCI_GETXOFFSET))};
    for (int index = 0; index < 4; ++index)
        qToLittleEndian<quint64>(values[index], bytes + index * 8);
    return ue_payload_create(bytes, sizeof(bytes), &payload);
}

ue_status sendEditorAction(const NativeDocument &document, ScintillaEditBase *editor,
                           const NativeEventSink &sink, uint64_t action) {
    if (document.loading || document.failedProjection || document.pendingSeq)
        return UE_BUSY;
    // event владеет снимком только до успешного send; отказ очереди не теряет handle.
    ue_event event{};
    event.kind = UE_EVENT_ACTION;
    event.view_handle = document.handle;
    event.document_id = document.documentID;
    event.revision = document.projectedRevision;
    event.window_generation = document.windowGeneration;
    event.arg0 = action;
    event.request_id = document.selectionSerial;
    auto status = captureEditorState(editor, event.payload_handle);
    if (status != UE_OK)
        return status;
    status = sink(event);
    if (status != UE_OK)
        ue_payload_free(event.payload_handle);
    return status;
}

void ClipboardTransfer::reset() {
    draft_ = QByteArray();
    binding_ = {};
    received_ = expected_ = 0;
    remaining_ = 0;
    low_ = 0x80;
    high_ = 0xbf;
    valid_ = true;
    active_ = false;
}

bool ClipboardTransfer::validate(const QByteArray &payload) {
    // UTF-8 ограничивает continuation у первых bytes E0/ED/F0/F4: одного
    // QStringDecoder::hasError недостаточно для незавершённого хвоста Commit.
    for (const auto value : payload) {
        const auto byte = static_cast<uint8_t>(value);
        if (remaining_) {
            if (byte < low_ || byte > high_)
                return false;
            --remaining_;
            low_ = 0x80;
            high_ = 0xbf;
        } else if (byte <= 0x7f) {
            continue;
        } else if (byte >= 0xc2 && byte <= 0xdf) {
            remaining_ = 1;
        } else if (byte >= 0xe0 && byte <= 0xef) {
            remaining_ = 2;
            if (byte == 0xe0)
                low_ = 0xa0;
            if (byte == 0xed)
                high_ = 0x9f;
        } else if (byte >= 0xf0 && byte <= 0xf4) {
            remaining_ = 3;
            if (byte == 0xf0)
                low_ = 0x90;
            if (byte == 0xf4)
                high_ = 0x8f;
        } else {
            return false;
        }
    }
    return true;
}

ue_status ClipboardTransfer::execute(const ue_request &request, const QByteArray &payload) {
    if (request.flags || !request.arg1)
        return UE_INVALID;
    if (request.kind == UE_CMD_CLIPBOARD_BEGIN) {
        if (active_)
            return UE_BUSY;
#if QT_VERSION >= QT_VERSION_CHECK(6, 8, 0)
        const auto maxSize = QString().max_size();
#else
        // Формула QString::maxSize из qstring.h и QTypedArrayData::maxSize из qarraydata.h.
        const auto maxSize = (std::numeric_limits<qsizetype>::max() - sizeof(QtPrivate::AlignedQArrayData) - 1) / sizeof(QChar) - 1;
#endif
        if (!payload.isEmpty() || request.arg0 > uint64_t(maxSize))
            return UE_RESOURCE;
        reset();
        binding_ = request;
        expected_ = request.arg0;
        // Резерв создан после допуска Go; Qt allocation failure перехватывается
        // guarded boundary.
        draft_.reserve(qsizetype(expected_));
        active_ = true;
        return UE_OK;
    }
    if (!active_ || request.arg1 != binding_.arg1 || request.view_handle != binding_.view_handle ||
        request.document_id != binding_.document_id ||
        request.expected_revision != binding_.expected_revision ||
        request.window_generation != binding_.window_generation)
        return UE_STALE_REVISION;
    if (request.kind == UE_CMD_CLIPBOARD_ABORT) {
        reset();
        return UE_OK;
    }
    if (request.kind == UE_CMD_CLIPBOARD_CHUNK) {
        if (request.arg0 != received_ || uint64_t(payload.size()) > expected_ - received_) {
            reset();
            return UE_INVALID;
        }
        // Недопустимые байты проекции не отклоняют копирование: они уходят в
        // kProjectionMime, а текстовый формат получает U+FFFD.
        if (valid_ && !validate(payload))
            valid_ = false;
        draft_.append(payload);
        received_ += uint64_t(payload.size());
        return UE_OK;
    }
    if (request.kind == UE_CMD_CLIPBOARD_COMMIT) {
        if (!payload.isEmpty() || request.arg0 != received_ || received_ != expected_) {
            reset();
            return UE_INVALID;
        }
        if (valid_ && !remaining_) {
            QApplication::clipboard()->setText(QString::fromUtf8(draft_));
        } else {
            auto *data = new QMimeData;
            data->setText(QString::fromUtf8(draft_));
            data->setData(QString::fromLatin1(kProjectionMime), draft_);
            QApplication::clipboard()->setMimeData(data);
        }
        reset();
        return UE_OK;
    }
    return UE_INVALID;
}
} // namespace uniedit
