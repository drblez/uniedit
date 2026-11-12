#include "ispf_panel.h"
#include "panel_memory.h"
#include "terminal_theme.h"
#include <QApplication>
#include <QCheckBox>
#include <QComboBox>
#include <QGridLayout>
#include <QHBoxLayout>
#include <QKeyEvent>
#include <QKeySequence>
#include <QLabel>
#include <QLineEdit>
#include <QPainter>
#include <QPushButton>
#include <QRegularExpression>
#include <QScrollArea>
#include <QShortcut>
#include <QStyle>
#include <QVBoxLayout>

namespace uniedit {
namespace {
/** Ширина одной колонки экрана 3270 в пикселях шрифта виджета. */
int column(const QWidget *widget) { return QFontMetrics(widget->font()).horizontalAdvance(QLatin1Char('M')); }

/** Флажок Р7: отметка рисуется одной колонкой «/» или «_», а не индикатором
 * стиля, потому что индикатор QCheckBox не воспроизводит макет. Состояние,
 * сигналы и objectName остаются у QCheckBox, на него опираются тесты и проба. */
class FlagBox final : public QCheckBox {
  public:
    FlagBox(const QString &text, QWidget *parent) : QCheckBox(text, parent) {}
    QSize sizeHint() const override {
        const QFontMetrics metrics(font());
        return {2 * column(this) + metrics.horizontalAdvance(text()), metrics.height()};
    }
    QSize minimumSizeHint() const override { return sizeHint(); }

  protected:
    /** Щелчок по надписи переключает так же, как по отметке. */
    bool hitButton(const QPoint &pos) const override { return rect().contains(pos); }
    void keyPressEvent(QKeyEvent *event) override {
        if (event->text() == QStringLiteral("/")) {
            toggle();
            return;
        }
        QCheckBox::keyPressEvent(event);
    }
    /** Отметка — поле ввода (cyan), фокус показывается инверсией её колонки. */
    void paintEvent(QPaintEvent *) override {
        QPainter painter(this);
        const QRect mark(0, 0, column(this), height());
        const QColor field(isEnabled() ? terminal::Cyan : terminal::Dim);
        if (hasFocus()) painter.fillRect(mark, field);
        painter.setPen(hasFocus() ? QColor(terminal::Background) : field);
        painter.drawText(mark, Qt::AlignCenter, isChecked() ? QStringLiteral("/") : QStringLiteral("_"));
        painter.setPen(QColor(isEnabled() ? terminal::White : terminal::Dim));
        painter.drawText(rect().adjusted(2 * mark.width(), 0, 0, 0), Qt::AlignLeft | Qt::AlignVCenter, text());
    }
};
} // namespace

QString executeShortcutName() {
#ifdef Q_OS_MAC
    // Qt::ControlModifier обозначает Command, если приложение не отключило mapping.
    if(!QCoreApplication::testAttribute(Qt::AA_MacDontSwapCtrlAndMeta))return QStringLiteral("Cmd+Enter");
#endif
    return QStringLiteral("Ctrl+Enter");
}

IspfPanel::IspfPanel(QWidget *parent, const QString &title) : QDialog(parent) {
    auto *layout = new QVBoxLayout(this);
    auto *top = new QGridLayout;
    title_ = new QLabel(this); title_->setObjectName(QStringLiteral("ispf-title"));
    title_->setProperty("ispf", QStringLiteral("title")); title_->setTextFormat(Qt::PlainText);
    counter_ = new QLabel(this); counter_->setObjectName(QStringLiteral("ispf-counter"));
    counter_->setProperty("ispf", QStringLiteral("text")); counter_->setTextFormat(Qt::PlainText);
    // Обе надписи в одной ячейке: заголовок центрируется по всей ширине панели, как в макетах.
    top->addWidget(title_, 0, 0, Qt::AlignHCenter); top->addWidget(counter_, 0, 0, Qt::AlignRight);
    layout->addLayout(top);
    message_ = new QLabel(this); message_->setObjectName(QStringLiteral("ispf-message"));
    message_->setTextFormat(Qt::PlainText); message_->setWordWrap(true);
    // Пустая строка 2 сохраняет высоту строки, чтобы тело не смещалось при появлении сообщения.
    message_->setMinimumHeight(message_->fontMetrics().height());
    layout->addWidget(message_);
    auto *scroll = new QScrollArea(this);
    scroll->setFrameShape(QFrame::NoFrame); scroll->setWidgetResizable(true); scroll->setFocusPolicy(Qt::NoFocus);
    scroll->setMinimumWidth(80 * column(this));
    auto *content = new QWidget(scroll);
    body_ = new QGridLayout(content); body_->setContentsMargins(0, 0, 0, 0);
    scroll->setWidget(content);
    layout->addWidget(scroll, 1);
    // Строки клавиш идут вплотную, как строки текста экрана 3270.
    keyRows_ = new QVBoxLayout; keyRows_->setSpacing(0);
    layout->addLayout(keyRows_);
    setTitle(title);
    // Флажки и поля панели сохраняются между открытиями и запусками.
    installPanelMemory(this);
}

void IspfPanel::setTitle(const QString &title) { title_->setText(title); setWindowTitle(title); }

void IspfPanel::setCounter(const QString &text) { counter_->setText(text); }

void IspfPanel::message(const QString &text, const char *role) {
    message_->setText(text);
    message_->setProperty("ispf", QString::fromLatin1(role));
    // Селектор по динамическому свойству применяется только после повторной полировки.
    message_->style()->unpolish(message_); message_->style()->polish(message_);
}

QGridLayout *IspfPanel::body() const { return body_; }

QLineEdit *IspfPanel::field(const QString &label, const char *name) {
    auto *edit = new QLineEdit(this); edit->setObjectName(QString::fromLatin1(name));
    edit->setProperty("ispf", QStringLiteral("entry"));
    auto *prompt = new QLabel(label, this); prompt->setTextFormat(Qt::PlainText);
    prompt->setProperty("ispf", QStringLiteral("prompt")); prompt->setBuddy(edit);
    // Точки-заполнители « . . .» оформляют экран и не произносятся экранным диктором.
    edit->setAccessibleName(QString(label).remove(QRegularExpression(QStringLiteral("(\\s+\\.)+\\s*$"))));
    // Пустая QGridLayout сообщает rowCount() == 1 (конструктор вызывает expand(1, 1)).
    const int row = body_->count() ? body_->rowCount() : 0;
    body_->addWidget(prompt, row, 0); body_->addWidget(edit, row, 1);
    return edit;
}

QCheckBox *IspfPanel::flag(const QString &text, const char *name) {
    auto *box = new FlagBox(text, this); box->setObjectName(QString::fromLatin1(name));
    return box;
}

QPushButton *IspfPanel::key(int key, const QString &label, const char *name, std::function<void()> action, QWidget *context) {
    const bool enter = key == Qt::Key_Return || key == Qt::Key_Enter;
    const bool controlEnter = key == (Qt::CTRL | Qt::Key_Return).toCombined();
    const QString keyName = enter ? QStringLiteral("Enter") : controlEnter ? executeShortcutName() : QKeySequence(key).toString(QKeySequence::PortableText);
    auto *button = new QPushButton(keyName + QLatin1Char('=') + label, this);
    button->setObjectName(QString::fromLatin1(name)); button->setProperty("ispf", QStringLiteral("key"));
    // Щелчок мышью не забирает фокус: F4 и Enter относятся к полю, в котором стоит курсор.
    // autoDefault выключен, иначе Enter на кнопке в фокусе нажимал бы её вместо клавиши Enter.
    button->setFocusPolicy(Qt::TabFocus); button->setAutoDefault(false);
    if (action) QObject::connect(button, &QPushButton::clicked, this, std::move(action));
    // Перенос между надписями: строка клавиш занимает не больше 77 колонок — 80 колонок экрана
    // без начального пробела и двух последних колонок. Так перенесены строки макетов 1–3:
    // в макете 3 «F3=Выход» закончился бы в 79-й колонке и перенесён на следующую строку.
    // Колонки считаются по символам надписей, а не по пикселям, чтобы перенос не зависел от шрифта.
    const int columns = int(button->text().size());
    if (!keys_ || keyColumns_ + 2 + columns > 77) {
        keys_ = new QHBoxLayout; keys_->setSpacing(2 * column(this)); keys_->addStretch();
        keyRows_->addLayout(keys_);
        keyColumns_ = columns;
    } else {
        keyColumns_ += 2 + columns;
    }
    keys_->insertWidget(keys_->count() - 1, button);
    if (enter) {
        enter_ = button;
    } else if (key == Qt::Key_F4) {
        // F4 не регистрируется как QShortcut: QComboBox не принимает ShortcutOverride для F4,
        // и QShortcut перехватил бы клавишу, которой QComboBox сам открывает список.
        list_ = button;
        QObject::connect(button, &QPushButton::clicked, this, [this] { showList(); });
    } else {
        new QShortcut(QKeySequence(key), context ? context : this, button, &QPushButton::click,
                      context ? Qt::WidgetWithChildrenShortcut : Qt::WindowShortcut);
        if(controlEnter)
            new QShortcut(QKeySequence(Qt::CTRL | Qt::Key_Enter),this,button,&QPushButton::click,Qt::WindowShortcut);
    }
    return button;
}

void IspfPanel::keyPressEvent(QKeyEvent *event) {
    // Сюда доходят только клавиши, не принятые виджетом в фокусе: Enter в QPlainTextEdit
    // переносит строку, а Ctrl+Enter редактор не принимает и выполняет действие.
    if ((event->key() == Qt::Key_Return || event->key() == Qt::Key_Enter) && enter_) {
        enter_->click();
        return;
    }
    // F4, которую не принял виджет в фокусе (например, поле образца поиска), открывает
    // список панели: иначе клавиша действовала только при фокусе на самом списке.
    if (event->key() == Qt::Key_F4 && list_ && list_->isVisible() && list_->isEnabled()) {
        showList();
        return;
    }
    QDialog::keyPressEvent(event);
}
void IspfPanel::showList() {
    // Список в фокусе открывается сам; иначе — первый видимый доступный список панели,
    // чтобы F4 не оставалась без действия, когда курсор стоит в текстовом поле.
    auto *combo = qobject_cast<QComboBox *>(focusWidget());
    if (!combo)
        for (auto *candidate : findChildren<QComboBox *>())
            if (candidate->isVisible() && candidate->isEnabled()) {
                combo = candidate;
                break;
            }
    if (!combo) {
        QApplication::beep();
        return;
    }
    combo->setFocus(Qt::ShortcutFocusReason);
    combo->showPopup();
}
} // namespace uniedit
