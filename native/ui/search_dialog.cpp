#include "search_dialog.h"
#include <QCheckBox>
#include <QComboBox>
#include <QDialogButtonBox>
#include <QFileDialog>
#include <QFormLayout>
#include <QHBoxLayout>
#include <QLabel>
#include <QLineEdit>
#include <QPlainTextEdit>
#include <QPushButton>
#include <QSpinBox>
#include <QTextCursor>
#include <QTextDocument>
#include <QVBoxLayout>
#include <algorithm>
#include <limits>

namespace uniedit {
SearchDialog::SearchDialog(bool current, bool opened, bool directory, QWidget *parent,bool replace)
    : QDialog(parent),replace_(replace) {
    setWindowTitle(QStringLiteral("Поиск")); setModal(true); resize(700, 430);
    setObjectName(QStringLiteral("full-search-dialog"));
    auto *layout = new QVBoxLayout(this);
    auto *form = new QFormLayout;
    pattern_ = new QPlainTextEdit(this); pattern_->setObjectName(QStringLiteral("search-pattern"));
    pattern_->setLineWrapMode(QPlainTextEdit::NoWrap); pattern_->setMaximumBlockCount(0);
    pattern_->setMaximumHeight(100); form->addRow(QStringLiteral("Текст или выражение:"), pattern_);
    if(replace_){
        setWindowTitle(QStringLiteral("Заменить всё в текущем документе"));
        replacement_=new QPlainTextEdit(this);replacement_->setObjectName(QStringLiteral("search-replacement"));
        replacement_->setLineWrapMode(QPlainTextEdit::NoWrap);replacement_->setMaximumBlockCount(0);replacement_->setMaximumHeight(100);
        form->addRow(QStringLiteral("Замена ($1, ${name}, $$ в regexp):"),replacement_);
    }
    scope_ = new QComboBox(this); scope_->setObjectName(QStringLiteral("search-scope"));
    if (current) scope_->addItem(QStringLiteral("Текущий документ — буфер"), 1);
    if (opened) scope_->addItem(QStringLiteral("Открытые документы — буферы"), 2);
    scope_->addItem(QStringLiteral("Каталог — файлы на диске"), 3);
    if (directory) scope_->setCurrentIndex(scope_->findData(3));
    if(replace_){scope_->setCurrentIndex(scope_->findData(1));scope_->setEnabled(false);}
    form->addRow(QStringLiteral("Область и источник:"), scope_);
    auto *folder = new QWidget(this); auto *folderLayout = new QHBoxLayout(folder);
    folderLayout->setContentsMargins(0, 0, 0, 0);
    directory_ = new QLineEdit(this); directory_->setObjectName(QStringLiteral("search-directory"));
    directory_->setMaxLength(std::numeric_limits<int>::max());
    browse_ = new QPushButton(QStringLiteral("Выбрать…"), this);
    folderLayout->addWidget(directory_); folderLayout->addWidget(browse_);
    form->addRow(QStringLiteral("Каталог:"), folder);
    recursive_ = new QCheckBox(QStringLiteral("Включая вложенные каталоги"), this); recursive_->setChecked(true);
    form->addRow(QString(), recursive_);
    encoding_ = new QComboBox(this); encoding_->setObjectName(QStringLiteral("search-encoding"));
    for (const auto &name : {QStringLiteral("BOM / UTF-8"), QStringLiteral("UTF-8"),
            QStringLiteral("UTF-8 с BOM"), QStringLiteral("UTF-16 LE с BOM"), QStringLiteral("UTF-16 BE с BOM"),
            QStringLiteral("Windows-1251"), QStringLiteral("Windows-1252"), QStringLiteral("KOI8-R"), QStringLiteral("CP866")})
        encoding_->addItem(name);
    form->addRow(QStringLiteral("Кодировка файлов:"), encoding_);
    layout->addLayout(form);
    auto *options = new QHBoxLayout;
    regexp_ = new QCheckBox(QStringLiteral("Регулярное выражение"), this); regexp_->setObjectName(QStringLiteral("search-regexp"));
    sensitive_ = new QCheckBox(QStringLiteral("Учитывать регистр"), this); sensitive_->setChecked(true);
    word_ = new QCheckBox(QStringLiteral("Слово целиком"), this);
    options->addWidget(regexp_); options->addWidget(sensitive_); options->addWidget(word_); layout->addLayout(options);
    seconds_ = new QSpinBox(this); seconds_->setRange(1, std::numeric_limits<int>::max()); seconds_->setValue(30);
    seconds_->setSuffix(QStringLiteral(" с"));
    auto *budget = new QFormLayout; budget->addRow(QStringLiteral("Срок одного regexp-вызова:"), seconds_); layout->addLayout(budget);
    message_ = new QLabel(this); message_->setWordWrap(true); message_->setTextFormat(Qt::PlainText); layout->addWidget(message_);
    auto *buttons = new QDialogButtonBox(QDialogButtonBox::Cancel, this);
    next_ = buttons->addButton(QStringLiteral("Найти далее в текущем"), QDialogButtonBox::ActionRole); next_->setEnabled(current);
    next_->setObjectName(QStringLiteral("search-next"));
    all_ = buttons->addButton(QStringLiteral("Найти всё"), QDialogButtonBox::ActionRole);
    all_->setObjectName(QStringLiteral("search-all"));
    if(replace_){all_->setText(QStringLiteral("Заменить всё в текущем документе"));next_->hide();}
    layout->addWidget(buttons);
    QObject::connect(buttons, &QDialogButtonBox::rejected, this, &QDialog::reject);
    QObject::connect(next_, &QPushButton::clicked, this, [this] { submit(true); });
    QObject::connect(all_, &QPushButton::clicked, this, [this] { submit(false); });
    QObject::connect(scope_, &QComboBox::currentIndexChanged, this, [this] { scopeChanged(); });
    QObject::connect(browse_, &QPushButton::clicked, this, [this] {
        auto *picker = new QFileDialog(this, QStringLiteral("Область поиска"), directory_->text());
        picker->setAttribute(Qt::WA_DeleteOnClose); picker->setFileMode(QFileDialog::Directory);
        picker->setOption(QFileDialog::DontUseNativeDialog);
        picker->setOption(QFileDialog::ShowDirsOnly); picker->setOption(QFileDialog::DontResolveSymlinks);
        QObject::connect(picker, &QFileDialog::accepted, this, [this, picker] {
            const auto names = picker->selectedFiles(); if (!names.isEmpty()) directory_->setText(names.front());
        });
        picker->open();
    });
    scopeChanged();
}
void SearchDialog::prepareHandler(std::function<ue_status(uint64_t)> handler) { prepare_ = std::move(handler); }
uint64_t SearchDialog::patternUpperBytes() const { return uint64_t(std::max(0, pattern_->document()->characterCount() - 1)) * 4; }
void SearchDialog::scopeChanged() {
    const bool disk = !replace_ && scope_->currentData().toInt() == 3 && !submitted_;
    directory_->setEnabled(disk); recursive_->setEnabled(disk); encoding_->setEnabled(disk);
    browse_->setEnabled(disk);
}
void SearchDialog::inputEnabled(bool enabled) {
    pattern_->setReadOnly(!enabled); scope_->setEnabled(enabled&&!replace_); regexp_->setEnabled(enabled);
    if(replacement_)replacement_->setReadOnly(!enabled);
    sensitive_->setEnabled(enabled); word_->setEnabled(enabled); seconds_->setEnabled(enabled);
    all_->setEnabled(enabled); next_->setEnabled(enabled && scope_->findData(1) >= 0); scopeChanged();
}
void SearchDialog::submit(bool next) {
    if (submitted_ || !prepare_) return;
    if (next) scope_->setCurrentIndex(scope_->findData(1));
    if (!regexp_->isChecked() && pattern_->document()->isEmpty()) { message_->setText(QStringLiteral("Введите текст для поиска.")); return; }
    if (scope_->currentData().toInt() == 3 && directory_->text().isEmpty()) { message_->setText(QStringLiteral("Укажите каталог поиска.")); return; }
    characters_ = uint64_t(std::max(0, pattern_->document()->characterCount() - 1));
    replacementCharacters_=replacement_?uint64_t(std::max(0,replacement_->document()->characterCount()-1)):0;
    submitted_ = true; granted_ = false; nextAction_ = next;
    // После Submit остаются только frozen документы для admitted чтения.
    // Не даём queued paint заново раскладывать огромную строку с font fallback
    // между budget event и Grant: он заблокировал бы сам ACK/отмену Qt.
    setUpdatesEnabled(false); inputEnabled(false); hide();
    const auto result = prepare_((characters_+replacementCharacters_) * 4);
    if (result != UE_OK) retry(QStringLiteral("Поиск ожидает освобождения очереди. Повторите действие."));
}
ue_status SearchDialog::grant(uint64_t credit, QJsonObject &metadata) {
    if (!submitted_ || granted_ || uint64_t(std::max(0, pattern_->document()->characterCount() - 1)) != characters_) return UE_INVALID;
    if (replacement_&&uint64_t(std::max(0,replacement_->document()->characterCount()-1))!=replacementCharacters_)return UE_INVALID;
    if (credit < (characters_+replacementCharacters_) * 4 + (2 << 20)) return UE_RESOURCE;
    QJsonObject value;
    value.insert(QStringLiteral("action"),replace_?QStringLiteral("replace"):nextAction_ ? QStringLiteral("next") : QStringLiteral("all"));
    value.insert(QStringLiteral("pattern_units"),qint64(characters_));value.insert(QStringLiteral("replacement_units"),qint64(replacementCharacters_));
    value.insert(QStringLiteral("scope"), scope_->currentData().toInt());
    value.insert(QStringLiteral("directory"), directory_->text());
    value.insert(QStringLiteral("recursive"), recursive_->isChecked());
    value.insert(QStringLiteral("encoding"), encoding_->currentIndex());
    value.insert(QStringLiteral("regexp"), regexp_->isChecked());
    value.insert(QStringLiteral("case"), sensitive_->isChecked()); value.insert(QStringLiteral("word"), word_->isChecked());
    value.insert(QStringLiteral("budget_seconds"), seconds_->value());
    metadata = std::move(value); granted_ = true; hide();
    return UE_OK;
}
ue_status SearchDialog::read(uint64_t offset, QByteArray &bytes, uint64_t &next, bool &done,bool replacement) const {
    const auto characters=replacement?replacementCharacters_:characters_;
    if (!granted_ || (replacement&&!replacement_) || offset > characters) return UE_INVALID;
    const auto count = std::min(uint64_t(16384), characters - offset);
    int end = int(offset + count);
    auto *document = replacement?replacement_->document():pattern_->document();
    // QTextCursor адресует UTF-16: переносим пару суррогатов целиком в следующую
    // порцию. Сама query document заморожена до finish/cancel, полного snapshot нет.
    if (end < int(characters) && end > int(offset) && document->characterAt(end - 1).isHighSurrogate()) --end;
    QTextCursor cursor(document); cursor.setPosition(int(offset)); cursor.setPosition(end, QTextCursor::KeepAnchor);
    QString part = cursor.selectedText(); part.replace(QChar(0x2029), QChar('\n'));
    for (int i = 0; i < part.size(); ++i) {
        if (part[i].isHighSurrogate()) {
            if (i + 1 == part.size() || !part[i + 1].isLowSurrogate()) return UE_INVALID;
            ++i;
        } else if (part[i].isLowSurrogate()) return UE_INVALID;
    }
    bytes = part.toUtf8(); next = uint64_t(end); done = next == characters;
    return bytes.size() <= 64 << 10 ? UE_OK : UE_RESOURCE;
}
void SearchDialog::retry(const QString &message) { submitted_ = false; granted_ = false; message_->setText(message); inputEnabled(true); setUpdatesEnabled(true); show(); }
} // namespace uniedit
