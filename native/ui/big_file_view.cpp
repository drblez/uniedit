#include "big_file_view.h"
#include "bridge_internal.h"
#include <QApplication>
#include <QCloseEvent>
#include <QFontDatabase>
#include <QKeyEvent>
#include <QPainter>
#include <QScrollBar>
#include <QStringDecoder>
#include <limits>

namespace uniedit {
namespace {
constexpr uint64_t pageBudget = 4 * 1024 * 1024, fragmentBudget = 64 * 1024, fragmentCost = 512,
                   pageCost = 1024;
bool validUTF8(const QByteArray &text) {
    QStringDecoder decoder(QStringDecoder::Utf8, QStringConverter::Flag::Stateless);
    const QString checked = decoder.decode(text);
    return !decoder.hasError();
}
} // namespace
BigFileView::BigFileView(NativeEventSink sink) : sink_(std::move(sink)) {
    setFont(QFontDatabase::systemFont(QFontDatabase::FixedFont));
    setWindowTitle(QStringLiteral("UniEdit"));
    resize(960, 640);
    setFocusPolicy(Qt::StrongFocus);
    QObject::connect(verticalScrollBar(), &QScrollBar::valueChanged, viewport(),
                     qOverload<>(&QWidget::update));
    QObject::connect(horizontalScrollBar(), &QScrollBar::valueChanged, viewport(),
                     qOverload<>(&QWidget::update));
}
int BigFileView::lineHeight() const {
    return std::max(1, fontMetrics().height());
}
void BigFileView::beginPage() {
    // swap освобождает прежнюю capacity, в том числе после большой страницы.
    std::vector<Fragment>().swap(fragments_);
    textBytes_ = 0;
    maxPaintBytes_ = 0;
    loading_ = true;
    horizontalScrollBar()->setRange(0, 0);
    verticalScrollBar()->setRange(0, 0);
    viewport()->update();
}
uint64_t BigFileView::pageBytes() const {
    return pageCost + uint64_t(fragments_.capacity()) * fragmentCost + textBytes_;
}
uint64_t BigFileView::originalLine(size_t index) const {
    return index < fragments_.size() ? fragments_[index].line : 0;
}
ue_status BigFileView::appendFragment(uint64_t line, uint64_t offset, uint64_t flags,
                                      const QByteArray &text) {
    if (!loading_)
        return UE_BUSY;
    if (text.isEmpty() || uint64_t(text.size()) > fragmentBudget || offset != textBytes_ ||
        (flags & ~uint64_t(7)) || !validUTF8(text))
        return UE_INVALID;
    if ((flags & 4) && line)
        return UE_INVALID;
    // Один фрагмент — строка или часть строки. Layout нескольких строк не прячется
    // внутри одного 64-КиБ элемента.
    for (qsizetype i = 0; i < text.size(); ++i) {
        if (text[i] == '\n' && i != text.size() - 1)
            return UE_INVALID;
        if (text[i] == '\r' && i != text.size() - 1 && !(i == text.size() - 2 && text[i + 1] == '\n'))
            return UE_INVALID;
    }
    auto capacity = fragments_.capacity();
    if (fragments_.size() == capacity)
        capacity = capacity ? capacity * 2 : 1;
    if (pageCost + uint64_t(capacity) * fragmentCost + textBytes_ + uint64_t(text.size()) > pageBudget)
        return UE_RESOURCE;
    if (capacity != fragments_.capacity())
        fragments_.reserve(capacity);
    QByteArray owned(text.constData(), text.size());
    fragments_.push_back({line, flags, std::move(owned)});
    textBytes_ += uint64_t(text.size());
    return UE_OK;
}
ue_status BigFileView::finishPage() {
    if (!loading_)
        return UE_INVALID;
    loading_ = false;
    updateScroll();
    viewport()->update();
    return UE_OK;
}
void BigFileView::updateScroll() {
    const int rows = std::max(1, viewport()->height() / lineHeight());
    verticalScrollBar()->setPageStep(rows);
    verticalScrollBar()->setRange(0, std::max(0, int(fragments_.size()) - rows));
}
void BigFileView::resizeEvent(QResizeEvent *event) {
    QAbstractScrollArea::resizeEvent(event);
    updateScroll();
}
void BigFileView::paintEvent(QPaintEvent *) {
    QPainter painter(viewport());
    painter.fillRect(viewport()->rect(), palette().base());
    const auto status = guarded([&]() -> ue_status {
        painter.setFont(font());
        painter.setPen(palette().text().color());
        if (loading_) {
            painter.drawText(12, lineHeight(), QStringLiteral("Загрузка…"));
            return UE_OK;
        }
        if (fragments_.empty()) {
            painter.drawText(12, lineHeight(), QStringLiteral("Нет видимых строк"));
            return UE_OK;
        }
        const int height = lineHeight();
        const int gutter = fontMetrics().horizontalAdvance(QStringLiteral("18446744073709551615 ↪ "));
        const size_t first = size_t(verticalScrollBar()->value());
        const size_t last = std::min(fragments_.size(), first + size_t(viewport()->height() / height + 2));
        for (size_t index = first; index < last; ++index) {
            const auto &fragment = fragments_[index];
            maxPaintBytes_ = std::max(maxPaintBytes_, uint64_t(fragment.text.size()));
            const int baseline = int(index - first) * height + fontMetrics().ascent();
            painter.setPen(palette().color(QPalette::Disabled, QPalette::Text));
            QString number = fragment.line ? QString::number(fragment.line) : QStringLiteral("?");
            if (fragment.flags & 4)
                number = QStringLiteral("…");
            if (fragment.flags & 1)
                number += QStringLiteral(" ↪");
            painter.drawText(0, baseline - fontMetrics().ascent(), gutter - 8, height,
                             Qt::AlignRight | Qt::AlignTop, number);
            QString text = QString::fromUtf8(fragment.text);
            while (text.endsWith(QChar('\n')) || text.endsWith(QChar('\r')))
                text.chop(1);
            const int width = fontMetrics().horizontalAdvance(text);
            horizontalScrollBar()->setRange(0, std::max(horizontalScrollBar()->maximum(),
                                                        width - std::max(1, viewport()->width() - gutter)));
            painter.save();
            painter.setClipRect(gutter, 0, std::max(0, viewport()->width() - gutter), viewport()->height());
            painter.setPen(palette().text().color());
            painter.drawText(gutter - horizontalScrollBar()->value(), baseline, text);
            painter.restore();
            if (fragment.flags & 2) {
                painter.setPen(palette().color(QPalette::Disabled, QPalette::Text));
                painter.drawText(viewport()->width() - 20, baseline, QStringLiteral("↪"));
            }
        }
        return UE_OK;
    });
    if (status != UE_OK) {
        painter.setPen(palette().text().color());
        painter.drawText(12, lineHeight(), QStringLiteral("Не удалось отобразить фрагмент"));
    }
}
void BigFileView::action(uint64_t kind) noexcept {
    const auto status = guarded([&]() -> ue_status {
        ue_event event{};
        event.kind = UE_EVENT_ACTION;
        event.arg0 = kind;
        event.arg1 = uint64_t(verticalScrollBar()->value());
        return sink_(event);
    });
    if (status != UE_OK)
        QApplication::beep();
}
void BigFileView::keyPressEvent(QKeyEvent *event) {
    if (event->matches(QKeySequence::SelectAll)) {
        action(UE_ACTION_SELECT_ALL);
        event->accept();
        return;
    }
    if (event->matches(QKeySequence::Save)) {
        action(UE_ACTION_SAVE);
        event->accept();
        return;
    }
    if (event->key() == Qt::Key_PageDown) {
        if (verticalScrollBar()->value() == verticalScrollBar()->maximum())
            action(UE_ACTION_NEXT_PAGE);
        else
            verticalScrollBar()->setValue(verticalScrollBar()->value() + verticalScrollBar()->pageStep());
        event->accept();
        return;
    }
    if (event->key() == Qt::Key_PageUp) {
        if (!verticalScrollBar()->value())
            action(UE_ACTION_PREVIOUS_PAGE);
        else
            verticalScrollBar()->setValue(verticalScrollBar()->value() - verticalScrollBar()->pageStep());
        event->accept();
        return;
    }
    QAbstractScrollArea::keyPressEvent(event);
}
void BigFileView::closeEvent(QCloseEvent *event) {
    action(UE_ACTION_CLOSE);
    event->ignore();
}
} // namespace uniedit
