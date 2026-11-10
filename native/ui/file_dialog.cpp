#include "file_dialog.h"
#include "bridge_internal.h"
#include <QApplication>
#include <QDir>
#include <QFileDialog>
#include <QStringEncoder>
#include <QWidget>
namespace uniedit {
namespace {
/** localPath проверяет абсолютный локальный UTF-8 путь без NUL/URI/удалённого namespace; диска не касается. */
bool localPath(const QString &path) {
    if (path.isEmpty() || path.contains(QChar(0)) || !QDir::isAbsolutePath(path) ||
        path.startsWith(QStringLiteral("//")) || path.startsWith(QStringLiteral("\\\\")) ||
        path.contains(QStringLiteral("://")) || path.startsWith(QStringLiteral(":")))
        return false;
    QStringEncoder encoder(QStringEncoder::Utf8);
    const QByteArray bytes = encoder(path);
    return !encoder.hasError();
}
} // namespace
FileDialog::FileDialog(QWidget *parent, NativeEventSink sink)
    : QObject(parent), window_(parent), sink_(std::move(sink)) {
    timer_.setInterval(8);
    connect(&timer_, &QTimer::timeout, this, [this] { pump(); });
}
bool FileDialog::ready() const { return !dialog_ && pending_.isEmpty() && !awaiting_; }
bool FileDialog::local(const QUrl &url) {
    return url.isValid() && url.isLocalFile() && url.host().isEmpty() &&
           localPath(url.toLocalFile());
}
ue_status FileDialog::open() {
    if (!ready())
        return UE_BUSY;
    auto *dialog = new QFileDialog(window_, QStringLiteral("Открыть файл"));
    dialog_ = dialog;
    dialog->setObjectName(QStringLiteral("open-local-files"));
    dialog->setAttribute(Qt::WA_DeleteOnClose);
    // Qt picker наследует встроенный шрифт/палитру на всех ОС.
    dialog->setOption(QFileDialog::DontUseNativeDialog);
    dialog->setOption(QFileDialog::DontResolveSymlinks);
    dialog->setOption(QFileDialog::ReadOnly);
    dialog->setOption(QFileDialog::DontUseCustomDirectoryIcons);
    dialog->setAcceptMode(QFileDialog::AcceptOpen);
    dialog->setFileMode(QFileDialog::ExistingFiles);
    dialog->setSupportedSchemes({QStringLiteral("file")});
    connect(dialog, &QFileDialog::filesSelected, this, [this](const QStringList &paths) {
        const auto status = guarded([&] { return enqueue(paths); });
        if (status != UE_OK) {
            failure_ = status;
            timer_.start();
        }
    });
    // Non-blocking dialog: Qt/Go event loops и независимый WAL продолжают работу.
    dialog->setWindowModality(Qt::WindowModal);
    dialog->show();
    return UE_OK;
}
void FileDialog::cancel() {
    timer_.stop();
    pending_.clear();
    next_ = 0;
    awaiting_ = 0;
    failure_ = UE_OK;
    if (dialog_)
        dialog_->reject();
}
ue_status FileDialog::acknowledge(uint64_t token) {
    if (!token || token != awaiting_)
        return UE_STALE_REVISION;
    awaiting_ = 0;
    if (++next_ == pending_.size()) {
        pending_.clear();
        next_ = 0;
    }
    if (!pending_.isEmpty())
        timer_.start();
    return UE_OK;
}
ue_status FileDialog::enqueue(QStringList paths) {
    if (!pending_.isEmpty())
        return UE_BUSY;
    for (const auto &path : paths)
        if (!localPath(path))
            return UE_INVALID;
    if (paths.isEmpty())
        return UE_OK;
    pending_ = std::move(paths);
    next_ = 0;
    failure_ = UE_OK;
    timer_.start();
    return UE_OK;
}
void FileDialog::pump() noexcept {
    const auto status = guarded([&]() -> ue_status {
        if (pending_.isEmpty() && failure_ == UE_OK) {
            timer_.stop();
            return UE_OK;
        }
        if (awaiting_) {
            timer_.stop();
            return UE_OK;
        }
        if (pending_.isEmpty()) {
            pending_.append(QString());
            next_ = 0;
        }
        ue_event event{};
        event.kind = UE_EVENT_OPEN_PATH;
        event.arg0 = UE_ACTION_OPEN;
        event.status = failure_;
        if (failure_ == UE_OK) {
            QStringEncoder encoder(QStringEncoder::Utf8);
            const QByteArray path = encoder(pending_[next_]);
            if (encoder.hasError())
                event.status = UE_INVALID;
            else if (uint64_t(path.size()) > UE_MAX_PAYLOAD_BYTES)
                event.status = UE_RESOURCE;
            else {
                const auto created =
                    ue_payload_create(reinterpret_cast<const uint8_t *>(path.constData()),
                                      uint64_t(path.size()), &event.payload_handle);
                if (created != UE_OK)
                    return created;
            }
        }
        const auto token = newHandle();
        if (!token) {
            if (event.payload_handle)
                ue_payload_free(event.payload_handle);
            return UE_RESOURCE;
        }
        event.arg1 = token;
        ue_status sent = UE_EXCEPTION;
        try {
            sent = sink_(event);
        } catch (...) {
            if (event.payload_handle)
                ue_payload_free(event.payload_handle);
            throw;
        }
        if (sent != UE_OK) {
            if (event.payload_handle)
                ue_payload_free(event.payload_handle);
            return sent;
        }
        failure_ = UE_OK;
        pending_[next_].clear();
        awaiting_ = token;
        timer_.stop();
        return UE_OK;
    });
    if (status != UE_OK && status != UE_BUSY)
        failure_ = status;
}
} // namespace uniedit
