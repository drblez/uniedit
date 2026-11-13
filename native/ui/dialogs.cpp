#include "dialogs.h"
#include "profile_settings.h"
#include "bridge_internal.h"
#include "file_panel.h"
#include "ispf_panel.h"
#include "panel_memory.h"
#include <QCheckBox>
#include <QCoreApplication>
#include <QDialogButtonBox>
#include <QFormLayout>
#include <QGridLayout>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLabel>
#include <QLineEdit>
#include <QPlainTextEdit>
#include <QPushButton>
#include <QStringDecoder>
#include <QTextBlock>
#include <QTextDocument>
#include <QTextLayout>
#include <QtMath>

namespace uniedit {
namespace {
/** Ширина одной колонки экрана 3270 в пикселях шрифта виджета. */
int column(const QWidget *widget) { return QFontMetrics(widget->font()).horizontalAdvance(QLatin1Char('M')); }

/** Текст Go в панели: только для чтения, без разметки, с переносом по словам, а слово
 * длиннее строки переносится в любом месте. Высота равна числу строк после переноса:
 * QPlainTextEdit сам её не подбирает, и вопрос скрывался бы прокруткой. */
class PromptText final : public QPlainTextEdit {
  public:
    PromptText(const QString &text, QWidget *parent) : QPlainTextEdit(parent) {
        setObjectName(QStringLiteral("ispf-text"));
        setProperty("ispf", QStringLiteral("text"));
        setReadOnly(true);
        setPlainText(text);
        setWordWrapMode(QTextOption::WrapAtWordBoundaryOrAnywhere);
        setFrameShape(QFrame::NoFrame);
        setVerticalScrollBarPolicy(Qt::ScrollBarAlwaysOff);
        setHorizontalScrollBarPolicy(Qt::ScrollBarAlwaysOff);
        // Текст не принимает фокус: Tab переходит между полем «Выбор ===>» и пунктами.
        setFocusPolicy(Qt::NoFocus);
        setSizePolicy(QSizePolicy::Expanding, QSizePolicy::Preferred);
    }
    bool hasHeightForWidth() const override { return true; }
    /** Повторяет раскладку QPlainTextDocumentLayout::layoutBlock для ширины @p width. */
    int heightForWidth(int width) const override {
        const QMargins frame = contentsMargins();
        const qreal margin = document()->documentMargin();
        const qreal lineWidth = width - frame.left() - frame.right() - 2 * margin;
        qreal height = 2 * margin;
        for (auto block = document()->begin(); block.isValid(); block = block.next()) {
            QTextLayout layout(block.text(), document()->defaultFont());
            layout.setTextOption(document()->defaultTextOption());
            layout.beginLayout();
            for (auto line = layout.createLine(); line.isValid(); line = layout.createLine()) {
                line.setLeadingIncluded(true);
                line.setLineWidth(lineWidth);
                height += line.height();
                if (line.leading() < 0)
                    height += qCeil(line.leading());
            }
            layout.endLayout();
        }
        // QPlainTextEditPrivate::adjustScrollbars считает видимой высоту окна без поля документа
        // и одного пикселя; без этого пикселя первая строка уходит за прокрутку.
        return qCeil(height) + 1 + frame.top() + frame.bottom();
    }
    /** Ширина тела панели — 80 колонок; QScrollArea запоминает первую подсказку размера. */
    QSize sizeHint() const override { return {80 * column(this), heightForWidth(80 * column(this))}; }
    QSize minimumSizeHint() const override { return {column(this), heightForWidth(80 * column(this))}; }
};

/** Пустая строка экрана между частями тела панели. */
void blank(IspfPanel *panel, int row) { panel->body()->setRowMinimumHeight(row, panel->fontMetrics().height()); }

/** Допустимые номера для сообщения об ошибке: «1», «1 или 2», «1, 2 или 3», «число от 1 до 8». */
QString range(int count) {
    if (count > 3)
        return QStringLiteral("число от 1 до %1").arg(count);
    QStringList numbers;
    for (int number = 1; number < count; ++number)
        numbers << QString::number(number);
    return count == 1 ? QStringLiteral("1") : numbers.join(QStringLiteral(", ")) + QStringLiteral(" или ") + QString::number(count);
}

/** Панель выбора по макетам 9–14: «Выбор ===>», текст Go, пронумерованные пункты choice-N.
 * Пункт выбирается щелчком или номером в поле; Enter без номера, F3, F12 и Esc — отмена.
 * Выбор закрывает панель через done(номер), отмена — reject(), то есть с кодом 0.
 * Неверный номер показывается красным в строке 2, панель остаётся открытой.
 * @param hint Строка под пунктами; пустая — строки нет (макет 14).
 * @param enter Название клавиши Enter; @param cancel Название клавиши F12.
 * Больше четырёх пунктов выводятся в две колонки (макет 14). */
IspfPanel *choicePanel(QWidget *parent, const QString &title, const QString &text, const QStringList &items,
                       const QString &hint, const QString &enter, const QString &cancel) {
    auto *panel = new IspfPanel(parent, title);
    auto *field = panel->field(QStringLiteral("Выбор ===>"), "choice-field");
    auto *body = panel->body();
    body->setColumnStretch(1, 1);
    blank(panel, 1);
    body->addWidget(new PromptText(text, panel), 2, 0, 1, 2);
    blank(panel, 3);
    auto *list = new QGridLayout;
    // Пункты начинаются в 5-й колонке экрана, на 3 колонки правее текста.
    list->setContentsMargins(3 * column(panel), 0, 0, 0);
    list->setSpacing(0);
    const int rows = items.size() > 4 ? int(items.size() + 1) / 2 : int(items.size());
    if (rows < items.size())
        list->setColumnMinimumWidth(0, 28 * column(panel));
    for (int index = 0; index < items.size(); ++index) {
        auto *item = new QPushButton(QStringLiteral("%1. %2").arg(index + 1).arg(items[index]), panel);
        item->setObjectName(QStringLiteral("choice-%1").arg(index + 1));
        item->setProperty("ispf", QStringLiteral("choice"));
        QObject::connect(item, &QPushButton::clicked, panel, [panel, field, index] {
            field->setText(QString::number(index+1));
            panel->done(index + 1);
        });
        list->addWidget(item, index % rows, index / rows, Qt::AlignLeft);
    }
    list->setColumnStretch(list->columnCount(), 1);
    body->addLayout(list, 4, 0, 1, 2);
    int row = 5;
    if (!hint.isEmpty()) {
        blank(panel, row);
        auto *note = new QLabel(hint, panel);
        note->setProperty("ispf", QStringLiteral("text"));
        note->setTextFormat(Qt::PlainText);
        note->setWordWrap(true);
        body->addWidget(note, row + 1, 0, 1, 2);
        row += 2;
    }
    // Пустая строка перед строкой клавиш; лишняя высота окна уходит в неё, а не между пунктами.
    blank(panel, row);
    body->setRowStretch(row, 1);
    const int count = int(items.size());
    panel->key(Qt::Key_Return, enter, "key-enter", [panel, field, count] {
        const QString typed = field->text().trimmed();
        if (typed.isEmpty()) {
            panel->reject();
            return;
        }
        bool number = false;
        const int choice = typed.toInt(&number);
        if (!number || choice < 1 || choice > count) {
            panel->message(QStringLiteral("Недопустимый выбор: введите %1.").arg(range(count)), "error");
            return;
        }
        panel->done(choice);
    });
    panel->key(Qt::Key_F3, QStringLiteral("Выход"), "key-f3", [panel] { panel->reject(); });
    panel->key(Qt::Key_F12, cancel, "key-f12", [panel] { panel->reject(); });
    field->setFocus();
    return panel;
}
} // namespace

Dialogs::Dialogs(QWidget *parent, NativeEventSink sink)
    : QObject(parent), sink_(std::move(sink)), parent_(parent) {
    timer_.setInterval(8);
    connect(&timer_, &QTimer::timeout, this, [this] { pump(); });
}

ue_status Dialogs::open(const ue_request &request, const QByteArray &payload) {
    if (dialog_ || pending_)
        return UE_BUSY;
    if (!parent_ || !request.request_id || request.arg0 < 1 || request.arg0 > 14 || request.arg1 ||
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
    } else if (request.arg0 == 1 || request.arg0 == 14) {
        // Панель ISPF (макет 2) вместо QFileDialog, который не воспроизводит оформление 3270.
        // В режиме Save панель принимает ровно один локальный путь, проверенный FileDialog::local.
        const bool lua = request.arg0 == 14;
        auto *picker = new FilePanel(parent_, lua ? FilePanel::Mode::Open : FilePanel::Mode::Save,
                                     lua ? QStringLiteral("Выполнить Lua-скрипт") : QStringLiteral("Сохранить как"), text);
        picker->setObjectName(lua ? QStringLiteral("uniedit-lua-dialog") : QStringLiteral("uniedit-save-dialog"));
        if (lua) picker->selectLuaScript();
        dialog_ = picker;
        connect(picker, &QDialog::finished, this, [this, picker](int result) {
            if (result == QDialog::Accepted && picker->selected().size() == 1)
                complete(1, picker->selected().front());
            else
                complete(0);
        });
    } else if (request.arg0 == 2 || request.arg0 == 3 || request.arg0 == 4 || request.arg0 == 9 || request.arg0 == 10 || request.arg0 == 12) {
        // Панель выбора ISPF (макеты 9–13) вместо QMessageBox: номер пункта равен коду ответа Go,
        // отмена (для вида 10 — «Позже») даёт 0, как прежняя кнопка по умолчанию.
        const QString cancelHint = QStringLiteral("Enter без номера, F3, F12 или Esc - отмена.");
        IspfPanel *panel = nullptr;
        if (request.arg0 == 2)
            panel = choicePanel(parent_, QStringLiteral("Несохранённые изменения"), text,
                                {QStringLiteral("Сохранить"), QStringLiteral("Не сохранять")},
                                QStringLiteral("Enter без номера, F3, F12 или Esc - отмена: документ остаётся открытым."),
                                QStringLiteral("Выполнить"), QStringLiteral("Отмена"));
        else if (request.arg0 == 12)
            panel = choicePanel(parent_, QStringLiteral("Файл изменён вне редактора"), text,
                                {QStringLiteral("Сохранить как…"), QStringLiteral("Перечитать файл")},
                                QStringLiteral("F12 или Esc - оставить текущий буфер и его Undo."),
                                QStringLiteral("Выполнить"), QStringLiteral("Отмена"));
        else if (request.arg0 == 3)
            panel = choicePanel(parent_, QStringLiteral("Файл назначения изменён"), text,
                                {QStringLiteral("Сохранить отдельную копию"), QStringLiteral("Перечитать файл"),
                                 QStringLiteral("Перезаписать")},
                                cancelHint, QStringLiteral("Выполнить"), QStringLiteral("Отмена"));
        else if (request.arg0 == 4)
            panel = choicePanel(parent_, QStringLiteral("Экспорт в файл"), text, {QStringLiteral("Сохранить отдельную копию")},
                                cancelHint, QStringLiteral("Выполнить"), QStringLiteral("Отмена"));
        else if (request.arg0 == 9)
            panel = choicePanel(parent_, QStringLiteral("Подтверждение"), text, {QStringLiteral("Да")}, cancelHint,
                                QStringLiteral("Выполнить"), QStringLiteral("Отмена"));
        else
            panel = choicePanel(parent_, QStringLiteral("Незавершённый экспорт"), text,
                                {QStringLiteral("Продолжить"), QStringLiteral("Отбросить экспорт")},
                                QStringLiteral("Enter без номера, F3, F12 или Esc - позже: решение откладывается."),
                                QStringLiteral("Выполнить"), QStringLiteral("Позже"));
        panel->setObjectName(QStringLiteral("uniedit-choice-dialog"));
        panel->setProperty("uniedit-memory-key",QStringLiteral("choice-%1").arg(request.arg0));
        dialog_ = panel;
        connect(panel, &QDialog::finished, this, [this](int result) { complete(uint64_t(result)); });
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
        // Имена флажков — ключи запоминания: флажки сохраняются между открытиями.
        matchCase->setObjectName(QStringLiteral("find-case"));
        wholeWord->setObjectName(QStringLiteral("find-word"));
        installPanelMemory(box);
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
    } else if (request.arg0 == 5) {
        // Выбор кодировки (макет 14) вместо списка QInputDialog: результат — номер кодировки.
        auto *panel = choicePanel(parent_, QStringLiteral("Выбор кодировки"), text,
                                  {QStringLiteral("UTF-8"), QStringLiteral("UTF-8 с BOM"), QStringLiteral("UTF-16 LE с BOM"),
                                   QStringLiteral("UTF-16 BE с BOM"), QStringLiteral("Windows-1251"),
                                   QStringLiteral("Windows-1252"), QStringLiteral("KOI8-R"), QStringLiteral("CP866")},
                                  QString(), QStringLiteral("Выбрать"), QStringLiteral("Отмена"));
        panel->setObjectName(QStringLiteral("uniedit-input-dialog"));
        panel->setProperty("uniedit-memory-key","open-encoding");
        auto *encodingChoice=panel->findChild<QLineEdit *>(QStringLiteral("choice-field"));
        encodingChoice->setText(QStringLiteral("1"));
        encodingChoice->setProperty("uniedit-remember",true);
        dialog_ = panel;
        connect(panel, &QDialog::finished, this, [this](int result) { complete(uint64_t(result)); });
    } else {
        // Ввод значения (макет 15) вместо QInputDialog; значение проверяет Go.
        auto *panel = new IspfPanel(parent_, QStringLiteral("Ввод значения"));
        panel->setObjectName(QStringLiteral("uniedit-input-dialog"));
        panel->body()->setColumnStretch(1, 1);
        panel->body()->addWidget(new PromptText(text, panel), 0, 0, 1, 2);
        blank(panel, 1);
        auto *value = panel->field(QStringLiteral("Значение . . ."), "input-value");
        value->setText(QStringLiteral("1"));
        if(request.arg0==13) {
            panel->setProperty("uniedit-memory-key","context-input");
            value->setProperty("uniedit-remember",true);
        }
        value->setMaximumWidth(34 * column(panel));
        panel->body()->setAlignment(value, Qt::AlignLeft);
        blank(panel, 3);
        panel->body()->setRowStretch(3, 1);
        panel->key(Qt::Key_Return, QStringLiteral("Выполнить"), "key-enter", [panel] { panel->accept(); });
        panel->key(Qt::Key_F3, QStringLiteral("Выход"), "key-f3", [panel] { panel->reject(); });
        panel->key(Qt::Key_F12, QStringLiteral("Отмена"), "key-f12", [panel] { panel->reject(); });
        value->setFocus();
        dialog_ = panel;
        connect(panel, &QDialog::finished, this, [this, value](int result) {
            complete(result == QDialog::Accepted ? 1 : 0, result == QDialog::Accepted ? value->text() : QString());
        });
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
