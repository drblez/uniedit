#include "dialogs.h"
#include "profile_settings.h"
#include "bridge_internal.h"
#include "file_dialog.h"
#include <QAbstractButton>
#include <QCheckBox>
#include <QCoreApplication>
#include <QDialogButtonBox>
#include <QFileDialog>
#include <QFormLayout>
#include <QInputDialog>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLineEdit>
#include <QMessageBox>
#include <QPushButton>
#include <QStringDecoder>

namespace uniedit {
Dialogs::Dialogs(QWidget *parent, NativeEventSink sink)
    : QObject(parent), sink_(std::move(sink)), parent_(parent) {
    timer_.setInterval(8);
    connect(&timer_, &QTimer::timeout, this, [this] { pump(); });
}

ue_status Dialogs::open(const ue_request &request, const QByteArray &payload) {
    if (dialog_ || pending_)
        return UE_BUSY;
    if (!parent_ || !request.request_id || request.arg0 < 1 || request.arg0 > 11 || request.arg1 ||
        request.flags)
        return UE_INVALID;
    QStringDecoder decoder(QStringDecoder::Utf8, QStringConverter::Flag::Stateless);
    const QString text = decoder(payload);
    if (decoder.hasError() || text.contains(QChar(0)))
        return UE_INVALID;
    binding_ = request;
    if (request.arg0==11) {
        const auto input=QJsonDocument::fromJson(payload);
        if(!input.isObject()) return UE_INVALID;
        dialog_=profileDialog(parent_,input.object(),[this](QByteArray value){complete(value.isEmpty()?0:1,QString::fromUtf8(value));});
    } else if (request.arg0 == 1) {
        auto *picker = new QFileDialog(parent_, QStringLiteral("Сохранить как"));
        picker->setObjectName(QStringLiteral("uniedit-save-dialog"));
        picker->setAcceptMode(QFileDialog::AcceptSave);
        picker->setFileMode(QFileDialog::AnyFile);
        picker->setSupportedSchemes({QStringLiteral("file")});
        picker->setOptions(QFileDialog::DontUseNativeDialog | QFileDialog::DontResolveSymlinks | QFileDialog::DontConfirmOverwrite |
                           QFileDialog::DontUseCustomDirectoryIcons);
        if (!text.isEmpty())
            picker->selectFile(text);
        dialog_ = picker;
        connect(picker, &QDialog::finished, this, [this, picker](int result) {
            const auto urls = picker->selectedUrls();
            if (result == QDialog::Accepted && urls.size() == 1 && FileDialog::local(urls.front()))
                complete(1, urls.front().toLocalFile());
            else
                complete(0);
        });
    } else if (request.arg0 == 2 || request.arg0 == 3 || request.arg0 == 4 || request.arg0 == 9 || request.arg0 == 10) {
        auto *box = new QMessageBox(parent_);
        box->setObjectName(QStringLiteral("uniedit-choice-dialog"));
        box->setWindowTitle(QStringLiteral("UniEdit"));
        box->setTextFormat(Qt::PlainText);
        box->setText(text);
        box->setIcon(QMessageBox::Warning);
        dialog_ = box;
        if (request.arg0 == 10) {
            auto *resume = box->addButton(QStringLiteral("Продолжить"), QMessageBox::AcceptRole);
            auto *discard = box->addButton(QStringLiteral("Отбросить экспорт"), QMessageBox::DestructiveRole);
            auto *later = box->addButton(QStringLiteral("Позже"), QMessageBox::RejectRole);
            box->setDefaultButton(later);
            connect(box, &QDialog::finished, this, [this, box, resume, discard](int) {
                complete(box->clickedButton() == resume ? 1 : box->clickedButton() == discard ? 2 : 0);
            });
        } else if (request.arg0 == 9) {
            box->setStandardButtons(QMessageBox::Yes | QMessageBox::Cancel);
            box->setDefaultButton(QMessageBox::Cancel);
            connect(box, &QDialog::finished, this,
                    [this](int result) { complete(result == QMessageBox::Yes ? 1 : 0); });
        } else if (request.arg0 == 2) {
            box->setStandardButtons(QMessageBox::Save | QMessageBox::Discard | QMessageBox::Cancel);
            box->setDefaultButton(QMessageBox::Cancel);
            connect(box, &QDialog::finished, this, [this](int result) {
                complete(result == QMessageBox::Save ? 1 : result == QMessageBox::Discard ? 2 : 0);
            });
        } else {
            // copy/overwrite pointers живут как дети box до finished; ни текст
            // документа, ни путь автоматически не интерпретируются как rich text.
            auto *copy = box->addButton(QStringLiteral("Сохранить отдельную копию"),
                                        QMessageBox::AcceptRole);
            QAbstractButton *reload = nullptr, *overwrite = nullptr;
            if (request.arg0 == 3) {
                reload =
                    box->addButton(QStringLiteral("Перечитать файл"), QMessageBox::DestructiveRole);
                overwrite =
                    box->addButton(QStringLiteral("Перезаписать"), QMessageBox::DestructiveRole);
            }
            auto *cancel = box->addButton(QMessageBox::Cancel);
            box->setDefaultButton(cancel);
            connect(box, &QDialog::finished, this, [this, box, copy, reload, overwrite](int) {
                auto *clicked = box->clickedButton();
                complete(clicked == copy                     ? 1
                         : reload && clicked == reload       ? 2
                         : overwrite && clicked == overwrite ? 3
                                                             : 0);
            });
        }
    } else if (request.arg0 == 7 || request.arg0 == 8) {
        auto *box = new QDialog(parent_);
        box->setObjectName(QStringLiteral("uniedit-find-dialog"));
        box->setWindowTitle(request.arg0 == 8 ? QStringLiteral("Заменить все")
                                              : QStringLiteral("Найти"));
        auto *layout = new QFormLayout(box);
        auto *pattern = new QLineEdit(text, box);
        pattern->setObjectName(QStringLiteral("find-pattern"));
        layout->addRow(QStringLiteral("Текст:"), pattern);
        auto *replacement = new QLineEdit(box);
        replacement->setObjectName(QStringLiteral("find-replacement"));
        if (request.arg0 == 8)
            layout->addRow(QStringLiteral("Заменить на:"), replacement);
        auto *matchCase = new QCheckBox(QStringLiteral("Учитывать регистр"), box);
        auto *wholeWord = new QCheckBox(QStringLiteral("Слово целиком"), box);
        layout->addRow(matchCase);
        layout->addRow(wholeWord);
        auto *buttons = new QDialogButtonBox(QDialogButtonBox::Ok | QDialogButtonBox::Cancel, box);
        buttons->button(QDialogButtonBox::Ok)
            ->setText(request.arg0 == 8 ? QStringLiteral("Заменить все")
                                        : QStringLiteral("Найти далее"));
        layout->addRow(buttons);
        connect(buttons, &QDialogButtonBox::accepted, box, &QDialog::accept);
        connect(buttons, &QDialogButtonBox::rejected, box, &QDialog::reject);
        dialog_ = box;
        connect(box, &QDialog::finished, this,
                [this, pattern, replacement, matchCase, wholeWord](int result) {
                    if (result != QDialog::Accepted) {
                        complete(0);
                        return;
                    }
                    const QJsonObject data{{QStringLiteral("pattern"), pattern->text()},
                                           {QStringLiteral("replacement"), replacement->text()},
                                           {QStringLiteral("case"), matchCase->isChecked()},
                                           {QStringLiteral("word"), wholeWord->isChecked()}};
                    complete(1,
                             QString::fromUtf8(QJsonDocument(data).toJson(QJsonDocument::Compact)));
                });
    } else {
        auto *input = new QInputDialog(parent_);
        input->setObjectName(QStringLiteral("uniedit-input-dialog"));
        input->setWindowTitle(QStringLiteral("UniEdit"));
        input->setLabelText(text);
        input->setInputMode(QInputDialog::TextInput);
        dialog_ = input;
        if (request.arg0 == 5) {
            const QStringList encodings{
                QStringLiteral("UTF-8"),           QStringLiteral("UTF-8 с BOM"),
                QStringLiteral("UTF-16 LE с BOM"), QStringLiteral("UTF-16 BE с BOM"),
                QStringLiteral("Windows-1251"),    QStringLiteral("Windows-1252"),
                QStringLiteral("KOI8-R"),          QStringLiteral("CP866")};
            input->setComboBoxItems(encodings);
            input->setComboBoxEditable(false);
            connect(input, &QDialog::finished, this, [this, input, encodings](int result) {
                complete(result == QDialog::Accepted
                             ? uint64_t(encodings.indexOf(input->textValue()) + 1)
                             : 0);
            });
        } else {
            input->setTextValue(QStringLiteral("1"));
            connect(input, &QDialog::finished, this, [this, input](int result) {
                complete(result == QDialog::Accepted ? 1 : 0,
                         result == QDialog::Accepted ? input->textValue() : QString());
            });
        }
    }
    dialog_->setAttribute(Qt::WA_DeleteOnClose);
    dialog_->setWindowModality(Qt::WindowModal);
    dialog_->open();
    return UE_OK;
}

void Dialogs::cancel() {
    if (dialog_)
        dialog_->reject();
}
void Dialogs::complete(uint64_t choice, QString text) {
    choice_ = choice;
    text_ = std::move(text);
    pending_ = true;
    // Окно уже закрывается; новый запрос допускается после доставки его выбора.
    dialog_.clear();
    timer_.start();
    pump();
}

void Dialogs::pump() noexcept {
    if (!pending_)
        return;
    const auto result = guarded([&]() -> ue_status {
        ue_event event{};
        event.kind = UE_EVENT_DIALOG;
        event.request_id = binding_.request_id;
        event.view_handle = binding_.view_handle;
        event.document_id = binding_.document_id;
        event.revision = binding_.expected_revision;
        event.window_generation = binding_.window_generation;
        event.arg0 = binding_.arg0;
        event.arg1 = choice_;
        if (!text_.isEmpty()) {
            const auto bytes = text_.toUtf8();
            const auto status =
                ue_payload_create(reinterpret_cast<const uint8_t *>(bytes.constData()),
                                  bytes.size(), &event.payload_handle);
            if (status != UE_OK)
                return status;
        }
        const auto status = sink_(event);
        if (status != UE_OK && event.payload_handle)
            ue_payload_free(event.payload_handle);
        return status;
    });
    if (result == UE_BUSY)
        return;
    pending_ = false;
    timer_.stop();
    text_.clear();
    if (result != UE_OK)
        QCoreApplication::exit(70);
}
} // namespace uniedit
