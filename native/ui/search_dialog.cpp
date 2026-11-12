#include "search_dialog.h"
#include "file_panel.h"
#include <QCheckBox>
#include <QComboBox>
#include <QGridLayout>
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
namespace {
/** Надпись строки тела по макету: роль prompt, buddy — поле этой строки. */
QLabel *prompt(QWidget *parent, const QString &text, QWidget *buddy) {
    auto *label = new QLabel(text, parent); label->setTextFormat(Qt::PlainText);
    label->setProperty("ispf", QStringLiteral("prompt")); label->setBuddy(buddy);
    return label;
}

/** Многострочное поле запроса: Enter в нём переносит строку, Ctrl+Enter выполняет. */
QPlainTextEdit *query(QWidget *parent, const char *name) {
    auto *edit = new QPlainTextEdit(parent); edit->setObjectName(QString::fromLatin1(name));
    edit->setLineWrapMode(QPlainTextEdit::NoWrap); edit->setMaximumBlockCount(0); edit->setMaximumHeight(100);
    return edit;
}

/** Скрывает виджеты элемента сетки, включая виджеты вложенной строки. */
void hideItem(QLayoutItem *item) {
    if (auto *widget = item->widget()) widget->hide();
    if (auto *layout = item->layout())
        for (int index = 0; index < layout->count(); ++index) hideItem(layout->itemAt(index));
}
} // namespace

SearchDialog::SearchDialog(bool current, bool opened, bool directory, QWidget *parent,bool replace)
    : IspfPanel(parent, QStringLiteral("Поиск")), replace_(replace) {
    setModal(true);
    setObjectName(QStringLiteral("full-search-dialog"));
    setProperty("uniedit-memory-key",replace ? "replace-search" : directory ? "files-search" : "full-search-dialog");
    const int gap = 3 * fontMetrics().horizontalAdvance(QLatin1Char('M'));
    auto *grid = body();
    pattern_ = query(this, "search-pattern");
    grid->addWidget(prompt(this, QStringLiteral("Текст или регулярное выражение:"), pattern_), 0, 0, 1, 2);
    grid->addWidget(pattern_, 1, 0, 1, 2);
    if (replace_) {
        replacement_ = query(this, "search-replacement");
        grid->addWidget(prompt(this, QStringLiteral("Замена ($1, ${name}, $$ в regexp):"), replacement_), 2, 0, 1, 2);
        grid->addWidget(replacement_, 3, 0, 1, 2);
    }
    auto *hint = new QLabel(QStringLiteral("Enter в многострочных полях — новая строка. %1 — выполнить.").arg(executeShortcutName()),this);
    hint->setObjectName(QStringLiteral("search-key-hint"));
    hint->setTextFormat(Qt::PlainText);hint->setWordWrap(true);
    grid->addWidget(hint,grid->rowCount(),0,1,2);
    scope_ = new QComboBox(this); scope_->setObjectName(QStringLiteral("search-scope"));
    // Для обычного поиска и поиска в файлах память раздельная; выбранная область
    // сохраняется внутри своего режима, а фиксированные области исключаются ниже.
    if (current) scope_->addItem(QStringLiteral("Текущий документ — буфер"), 1);
    if (opened) scope_->addItem(QStringLiteral("Открытые документы — буферы"), 2);
    scope_->addItem(QStringLiteral("Каталог — файлы на диске"), 3);
    if (directory) scope_->setCurrentIndex(scope_->findData(3));
    int row = grid->rowCount();
    grid->addWidget(prompt(this, QStringLiteral("Область . . . ."), scope_), row, 0);
    grid->addWidget(scope_, row, 1, Qt::AlignLeft);
    directory_ = field(QStringLiteral("Каталог . . . ."), "search-directory");
    directory_->setMaxLength(std::numeric_limits<int>::max());
    // Каталог поиска запоминается вместе с флажками панели.
    directory_->setProperty("uniedit-remember", true);
    browse_ = key(Qt::Key_F6, QStringLiteral("Выбор"), "search-browse", [this] {
        // Панель ISPF (макет 3) вместо QFileDialog, который не воспроизводит оформление 3270;
        // после accept панель Directory возвращает ровно один существующий локальный каталог.
        auto *picker = new FilePanel(this, FilePanel::Mode::Directory, QStringLiteral("Область поиска"), directory_->text());
        picker->setObjectName(QStringLiteral("search-directory-picker"));
        picker->setAttribute(Qt::WA_DeleteOnClose);
        QObject::connect(picker, &QDialog::accepted, this, [this, picker] { directory_->setText(picker->selected().front()); });
        picker->open();
    });
    // «F6=Выбор» стоит справа от поля «Каталог», как в макете 4: строка поля забирает
    // кнопку из строки клавиш, QShortcut F6 остаётся у панели.
    row = grid->rowCount() - 1;
    grid->removeWidget(directory_);
    auto *folder = new QHBoxLayout;
    grid->addLayout(folder, row, 1);
    folder->addWidget(directory_); folder->addWidget(browse_);
    encoding_ = new QComboBox(this); encoding_->setObjectName(QStringLiteral("search-encoding"));
    for (const auto &name : {QStringLiteral("BOM / UTF-8"), QStringLiteral("UTF-8"),
            QStringLiteral("UTF-8 с BOM"), QStringLiteral("UTF-16 LE с BOM"), QStringLiteral("UTF-16 BE с BOM"),
            QStringLiteral("Windows-1251"), QStringLiteral("Windows-1252"), QStringLiteral("KOI8-R"), QStringLiteral("CP866")})
        encoding_->addItem(name);
    recursive_ = flag(QStringLiteral("Включая вложенные каталоги"), "search-recursive"); recursive_->setChecked(true);
    auto *files = new QHBoxLayout; files->setSpacing(gap);
    files->addWidget(encoding_); files->addWidget(recursive_); files->addStretch();
    row = grid->rowCount();
    grid->addWidget(prompt(this, QStringLiteral("Кодировка . . ."), encoding_), row, 0);
    grid->addLayout(files, row, 1);
    regexp_ = flag(QStringLiteral("Регулярное выражение"), "search-regexp");
    sensitive_ = flag(QStringLiteral("Учитывать регистр"), "search-case"); sensitive_->setChecked(true);
    word_ = flag(QStringLiteral("Слово целиком"), "search-word");
    // Флажки стоят столбцом в одной ячейке: скрытый флажок не оставляет пустой строки (макеты 6 и 8).
    auto *options = new QVBoxLayout; options->setSpacing(0);
    options->addWidget(regexp_); options->addWidget(sensitive_); options->addWidget(word_);
    row = grid->rowCount();
    grid->addWidget(prompt(this, QStringLiteral("Параметры . . ."), regexp_), row, 0, Qt::AlignTop);
    grid->addLayout(options, row, 1);
    seconds_ = new QSpinBox(this); seconds_->setRange(1, std::numeric_limits<int>::max()); seconds_->setValue(30);
    // Имя — ключ запоминания: срок regexp сохраняется вместе с флажками панели.
    seconds_->setObjectName(QStringLiteral("search-seconds"));
    seconds_->setSuffix(QStringLiteral(" с"));
    auto *note = new QLabel(QStringLiteral("срок одного вызова регулярного выражения"), this);
    note->setProperty("ispf", QStringLiteral("text")); note->setTextFormat(Qt::PlainText);
    auto *budget = new QHBoxLayout; budget->setSpacing(gap);
    budget->addWidget(seconds_); budget->addWidget(note); budget->addStretch();
    row = grid->rowCount();
    grid->addWidget(prompt(this, QStringLiteral("Срок regexp . ."), seconds_), row, 0);
    grid->addLayout(budget, row, 1);
    all_ = key((Qt::CTRL | Qt::Key_Return).toCombined(), QStringLiteral("Найти всё"), "search-all", [this] { submit(false); });
    next_ = key(Qt::Key_F5, QStringLiteral("Найти далее в текущем"), "search-next", [this] { submit(true); });
    next_->setEnabled(current);
    list_ = key(Qt::Key_F4, QStringLiteral("Список"), "key-f4", {});
    key(Qt::Key_F3, QStringLiteral("Выход"), "key-f3", [this] { reject(); });
    key(Qt::Key_F12, QStringLiteral("Отмена"), "key-f12", [this] { reject(); });
    if (replace_) {
        setTitle(QStringLiteral("Заменить всё в текущем документе"));
        all_->setText(executeShortcutName()+QStringLiteral("=Заменить всё в текущем документе"));
        fixScope();
    }
    QObject::connect(scope_, &QComboBox::currentIndexChanged, this, [this] { scopeChanged(); });
    scopeChanged();
}
void SearchDialog::fixScope() {
    fixed_ = true;
    scope_->setProperty("uniedit-transient",true);
    scope_->setCurrentIndex(scope_->findData(1)); scope_->setEnabled(false);
    // QShortcut F5 нажимает и скрытую кнопку, поэтому вместе с видимостью снимается доступность.
    next_->setEnabled(false); next_->hide(); list_->hide();
    hideRow(directory_); hideRow(encoding_);
}
void SearchDialog::hideRow(QWidget *widget) {
    auto *grid = body();
    for (int index = 0; index < grid->count(); ++index) {
        auto *item = grid->itemAt(index);
        if (item->widget() != widget && (!item->layout() || item->layout()->indexOf(widget) < 0)) continue;
        int row = 0, column = 0, rows = 0, columns = 0;
        grid->getItemPosition(index, &row, &column, &rows, &columns);
        for (column = 0; column < grid->columnCount(); ++column)
            if (auto *cell = grid->itemAtPosition(row, column)) hideItem(cell);
        return;
    }
}
void SearchDialog::setPattern(const QString &text) {
    pattern_->setPlainText(text);
    pattern_->selectAll();
}
void SearchDialog::setPatternCaption(const QString &text) {
    for(auto *label:findChildren<QLabel *>())if(label->buddy()==pattern_)label->setText(text);
}
void SearchDialog::prepareHandler(std::function<ue_status(uint64_t)> handler) { prepare_ = std::move(handler); }
uint64_t SearchDialog::patternUpperBytes() const { return uint64_t(std::max(0, pattern_->document()->characterCount() - 1)) * 4; }
void SearchDialog::scopeChanged() {
    const bool disk = !replace_ && scope_->currentData().toInt() == 3 && !submitted_;
    directory_->setEnabled(disk); recursive_->setEnabled(disk); encoding_->setEnabled(disk);
    browse_->setEnabled(disk);
}
void SearchDialog::inputEnabled(bool enabled) {
    // Зафиксированная область остаётся недоступной и после отказа допуска: в фильтре
    // и структурном поиске строка «Каталог» скрыта, дисковая область там недопустима.
    pattern_->setReadOnly(!enabled); scope_->setEnabled(enabled && !fixed_); regexp_->setEnabled(enabled);
    if(replacement_)replacement_->setReadOnly(!enabled);
    sensitive_->setEnabled(enabled); word_->setEnabled(enabled); seconds_->setEnabled(enabled);
    // Скрытая в зафиксированных режимах F5 не становится доступной: её QShortcut
    // нажал бы скрытую кнопку и отправил действие next вместо действия режима.
    all_->setEnabled(enabled); next_->setEnabled(enabled && !fixed_ && scope_->findData(1) >= 0); scopeChanged();
}
void SearchDialog::submit(bool next) {
    if (submitted_ || !prepare_) return;
    if (next) scope_->setCurrentIndex(scope_->findData(1));
    if (!regexp_->isChecked() && pattern_->document()->isEmpty()) { message(QStringLiteral("Введите текст для поиска."), "error"); return; }
    if (scope_->currentData().toInt() == 3 && directory_->text().isEmpty()) { message(QStringLiteral("Укажите каталог поиска."), "error"); return; }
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
void SearchDialog::retry(const QString &message) { submitted_ = false; granted_ = false; IspfPanel::message(message, "warning"); inputEnabled(true); setUpdatesEnabled(true); show(); }
} // namespace uniedit
