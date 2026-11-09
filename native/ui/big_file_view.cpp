#include "big_file_view.h"
#include "bridge_internal.h"
#include <QApplication>
#include <QCloseEvent>
#include <QFontDatabase>
#include <QKeyEvent>
#include <QPainter>
#include <QScrollBar>
#include <QStringDecoder>
#include <QTextCharFormat>
#include <QTextLayout>
#include <cstring>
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
int BigFileView::lineHeight() const { return std::max(1, fontMetrics().height()); }
void BigFileView::beginPage() {
    // Одна старая и одна новая страница: загрузка не меняет ни одного pixel
    // показанного документа. Неуспешный draft можно заменить следующим Begin.
    std::vector<Fragment>().swap(draft_);
    draftBytes_ = 0;
    loading_ = true;
}
uint64_t BigFileView::pageBytes() const {
    return pageCost + uint64_t(fragments_.capacity()) * fragmentCost + textBytes_ + styleBytes_ +
           uint64_t(draft_.capacity()) * fragmentCost + draftBytes_;
}
uint64_t BigFileView::originalLine(size_t index) const {
    return index < fragments_.size() ? fragments_[index].line : 0;
}
ue_status BigFileView::appendFragment(uint64_t line, uint64_t offset, uint64_t flags,
                                      const QByteArray &text) {
    if (!loading_)
        return UE_BUSY;
    if (text.isEmpty() || uint64_t(text.size()) > fragmentBudget || offset != draftBytes_ ||
        (flags & ~uint64_t(7)) || !validUTF8(text))
        return UE_INVALID;
    if ((flags & 4) && line)
        return UE_INVALID;
    // Один фрагмент — строка или часть строки. Layout нескольких строк не прячется
    // внутри одного 64-КиБ элемента.
    for (qsizetype i = 0; i < text.size(); ++i) {
        if (text[i] == '\n' && i != text.size() - 1)
            return UE_INVALID;
        if (text[i] == '\r' && i != text.size() - 1 &&
            !(i == text.size() - 2 && text[i + 1] == '\n'))
            return UE_INVALID;
    }
    auto capacity = draft_.capacity();
    if (draft_.size() == capacity)
        capacity = capacity ? capacity * 2 : 1;
    if (pageCost + uint64_t(capacity) * fragmentCost + draftBytes_ + uint64_t(text.size()) >
        pageBudget)
        return UE_RESOURCE;
    if (capacity != draft_.capacity())
        draft_.reserve(capacity);
    QByteArray owned(text.constData(), text.size());
    draft_.push_back({line, flags, std::move(owned), {}});
    draftBytes_ += uint64_t(text.size());
    return UE_OK;
}
ue_status BigFileView::finishPage() {
    if (!loading_)
        return UE_INVALID;
    fragments_.swap(draft_);
    std::vector<Fragment>().swap(draft_);
    textBytes_ = draftBytes_;
    draftBytes_ = styleBytes_ = maxPaintBytes_ = 0;
    loading_ = false;
    horizontalScrollBar()->setRange(0, 0);
    verticalScrollBar()->setValue(0);
    updateScroll();
    viewport()->update();
    return UE_OK;
}
ue_status BigFileView::applyPalette(const StylePalette &palette) {
    palette_ = palette;
    themeReady_ = true;
    for (auto &fragment : fragments_)
        fragment.roles.clear();
    styleBytes_ = 0;
    viewport()->update();
    return UE_OK;
}
ue_status BigFileView::applyRoles(uint64_t offset, const QByteArray &roles) {
    if (loading_ || !themeReady_ || offset > textBytes_ ||
        uint64_t(roles.size()) > textBytes_ - offset)
        return UE_INVALID;
    for (const unsigned char role : roles)
        if (role > 12)
            return UE_INVALID;
    uint64_t start = 0, needed = 0;
    for (const auto &fragment : fragments_) {
        const auto end = start + uint64_t(fragment.text.size());
        if (offset < end && offset + uint64_t(roles.size()) > start && fragment.roles.isEmpty())
            needed += fragment.text.size();
        start = end;
    }
    if (needed > pageBudget - pageBytes())
        return UE_RESOURCE;
    start = 0;
    for (auto &fragment : fragments_) {
        const auto end = start + uint64_t(fragment.text.size());
        const auto lo = std::max(start, offset),
                   hi = std::min(end, offset + uint64_t(roles.size()));
        if (lo < hi) {
            if (fragment.roles.isEmpty()) {
                fragment.roles = QByteArray(fragment.text.size(), char(0));
                styleBytes_ += fragment.roles.size();
            }
            std::memcpy(fragment.roles.data() + lo - start, roles.constData() + lo - offset,
                        size_t(hi - lo));
        }
        start = end;
    }
    viewport()->update();
    return UE_OK;
}
uint8_t BigFileView::roleAt(uint64_t offset) const {
    for (const auto &fragment : fragments_) {
        if (offset < uint64_t(fragment.text.size()))
            return fragment.roles.isEmpty() ? 0 : uint8_t(fragment.roles[qsizetype(offset)]);
        offset -= uint64_t(fragment.text.size());
    }
    return 0;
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
        if (fragments_.empty()) {
            if (loading_)
                return UE_OK;
            painter.drawText(12, lineHeight(), QStringLiteral("Нет видимых строк"));
            return UE_OK;
        }
        const int height = lineHeight();
        const int gutter =
            fontMetrics().horizontalAdvance(QStringLiteral("18446744073709551615 ↪ "));
        const size_t first = size_t(verticalScrollBar()->value());
        const size_t last =
            std::min(fragments_.size(), first + size_t(viewport()->height() / height + 2));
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
            horizontalScrollBar()->setRange(
                0, std::max(horizontalScrollBar()->maximum(),
                            width - std::max(1, viewport()->width() - gutter)));
            painter.save();
            painter.setClipRect(gutter, 0, std::max(0, viewport()->width() - gutter),
                                viewport()->height());
            painter.setPen(palette().text().color());
            if (themeReady_ && !fragment.roles.isEmpty()) {
                QTextLayout layout(text, font());
                QList<QTextLayout::FormatRange> formats;
                // Проход UTF-8→UTF-16 линейный: подсчёт QString(prefix) для каждого
                // run дал бы O(n²) на чередующихся стилях длинной строки.
                int utf16 = 0, runStart = 0;
                qsizetype byte = 0;
                uint8_t role = 0;
                const auto addFormat = [&](int end) {
                    if (end <= runStart)
                        return;
                    QTextCharFormat format;
                    format.setForeground(QColor::fromRgb(palette_.colors[role]));
                    format.setFontWeight(palette_.attributes[role] & 1 ? QFont::Bold
                                                                       : QFont::Normal);
                    format.setFontItalic(palette_.attributes[role] & 2);
                    format.setFontUnderline(palette_.attributes[role] & 4);
                    formats.push_back({runStart, end - runStart, format});
                    runStart = end;
                };
                while (utf16 < text.size() && byte < fragment.roles.size()) {
                    const auto next = uint8_t(fragment.roles[byte]);
                    if (next != role) {
                        addFormat(utf16);
                        role = next;
                    }
                    const auto first = uint8_t(fragment.text[byte]);
                    const int bytes = first < 0x80 ? 1 : first < 0xe0 ? 2 : first < 0xf0 ? 3 : 4;
                    utf16 += bytes == 4 ? 2 : 1;
                    byte += bytes;
                }
                addFormat(utf16);
                layout.setFormats(formats);
                layout.beginLayout();
                auto line = layout.createLine();
                if (line.isValid())
                    line.setLineWidth(std::numeric_limits<int>::max());
                layout.endLayout();
                layout.draw(&painter, QPointF(gutter - horizontalScrollBar()->value(),
                                              baseline - fontMetrics().ascent()));
            } else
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
            verticalScrollBar()->setValue(verticalScrollBar()->value() +
                                          verticalScrollBar()->pageStep());
        event->accept();
        return;
    }
    if (event->key() == Qt::Key_PageUp) {
        if (!verticalScrollBar()->value())
            action(UE_ACTION_PREVIOUS_PAGE);
        else
            verticalScrollBar()->setValue(verticalScrollBar()->value() -
                                          verticalScrollBar()->pageStep());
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
