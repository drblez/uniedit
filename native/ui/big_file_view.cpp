#include "big_file_view.h"
#include "terminal_theme.h"
#include "bridge_internal.h"
#include <QApplication>
#include <QCloseEvent>
#include <QKeyEvent>
#include <QMouseEvent>
#include <QPainter>
#include <QScrollBar>
#include <QStringDecoder>
#include <QTextCharFormat>
#include <QTextLayout>
#include <cstring>
#include <limits>

namespace uniedit {
namespace {
/** pageBudget/fragmentBudget ограничивают resident страницу/фрагмент, fragmentCost/pageCost учитывают overhead. */
constexpr uint64_t pageBudget = 4 * 1024 * 1024, fragmentBudget = 64 * 1024, fragmentCost = 512,
                   pageCost = 1024;
/** validUTF8 строго проверяет bounded фрагмент перед публикацией, без replacement символов. */
bool validUTF8(const QByteArray &text) {
    QStringDecoder decoder(QStringDecoder::Utf8, QStringConverter::Flag::Stateless);
    const QString checked = decoder.decode(text);
    return !decoder.hasError();
}
} // namespace
BigFileView::BigFileView(NativeEventSink sink) : sink_(std::move(sink)) {
    setFont(terminalFont());
    setWindowTitle(QStringLiteral("UniEdit"));
    resize(960, 640);
    setFocusPolicy(Qt::StrongFocus);
    selectionTimer_.setSingleShot(true);
    selectionTimer_.setInterval(20);
    connect(&selectionTimer_, &QTimer::timeout, this, [this] { sendSelection(); });
    QObject::connect(verticalScrollBar(), &QScrollBar::valueChanged, viewport(),
                     qOverload<>(&QWidget::update));
    QObject::connect(horizontalScrollBar(), &QScrollBar::valueChanged, viewport(),
                     qOverload<>(&QWidget::update));
}
int BigFileView::lineHeight() const { return std::max(1, fontMetrics().height()); }
void BigFileView::beginPage() {
    selectionTimer_.stop();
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
    selected_ = false;
    draftBytes_ = styleBytes_ = maxPaintBytes_ = 0;
    loading_ = false;
    selectionTimer_.stop();
    if (pendingKind_ == UE_ACTION_SELECT_POSITION) selecting_ = false;
    if (selecting_ && pendingKind_ == UE_ACTION_NAVIGATE) selectionTimer_.start(100);
    horizontalScrollBar()->setRange(0, 0);
    verticalScrollBar()->setValue(0);
    updateScroll();
    viewport()->update();
    return UE_OK;
}
ue_status BigFileView::setSelection(uint64_t start, uint64_t end) {
    if (loading_)
        return UE_BUSY;
    if (start > end || end > textBytes_)
        return UE_INVALID;
    const auto boundary = [&](uint64_t offset) {
        for (const auto &fragment : fragments_) {
            if (offset <= uint64_t(fragment.text.size()))
                return offset == uint64_t(fragment.text.size()) ||
                       (uint8_t(fragment.text[qsizetype(offset)]) & 0xc0) != 0x80;
            offset -= uint64_t(fragment.text.size());
        }
        return offset == 0;
    };
    if (!boundary(start) || !boundary(end))
        return UE_INVALID;
    selectionStart_ = start;
    selectionEnd_ = end;
    selected_ = true;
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
        if (fragments_.empty()) {
            if (loading_)
                return UE_OK;
            painter.drawText(12, lineHeight(), QStringLiteral("Нет видимых строк"));
            return UE_OK;
        }
        const int height = lineHeight();
        const int gutter = gutterWidth();
        const size_t first = size_t(verticalScrollBar()->value());
        const size_t last =
            std::min(fragments_.size(), first + size_t(viewport()->height() / height + 2));
        uint64_t fragmentOffset = 0;
        for (size_t index = 0; index < first; ++index)
            fragmentOffset += uint64_t(fragments_[index].text.size());
        for (size_t index = first; index < last; ++index) {
            const auto &fragment = fragments_[index];
            const auto fragmentEnd = fragmentOffset + uint64_t(fragment.text.size());
            const bool selected = selected_ && selectionStart_ < fragmentEnd &&
                                  selectionEnd_ >= fragmentOffset;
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
            if ((themeReady_ && !fragment.roles.isEmpty()) || selected) {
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
                while (themeReady_ && utf16 < text.size() && byte < fragment.roles.size()) {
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
                if (selected) {
                    const auto start = std::max(selectionStart_, fragmentOffset)-fragmentOffset;
                    const auto end = std::min(selectionEnd_, fragmentEnd)-fragmentOffset;
                    const int first = std::min(int(text.size()), int(QString::fromUtf8(fragment.text.constData(), qsizetype(start)).size()));
                    const int last = std::min(int(text.size()), int(QString::fromUtf8(fragment.text.constData(), qsizetype(end)).size()));
                    QTextCharFormat selection;
                    selection.setBackground(palette().highlight());
                    selection.setForeground(palette().highlightedText());
                    if (last > first)
                        formats.push_back({first, last-first, selection});
                    else if (selectionStart_ == selectionEnd_) {
                        painter.setPen(palette().highlight().color());
                        const auto x = gutter-horizontalScrollBar()->value()+fontMetrics().horizontalAdvance(text.left(first));
                        painter.drawLine(x, baseline-fontMetrics().ascent(), x, baseline+fontMetrics().descent());
                    }
                }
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
            fragmentOffset = fragmentEnd;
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
    if (event->key() >= Qt::Key_Home && event->key() <= Qt::Key_PageDown) {
        const auto status = guarded([&]() -> ue_status {
            ue_event action{};
            action.kind = UE_EVENT_ACTION;
            action.arg0 = UE_ACTION_NAVIGATE;
            action.arg1 = uint64_t(event->key()) |
                ((event->modifiers() & Qt::ShiftModifier) ? uint64_t(1) << 32 : 0) |
                ((event->modifiers() & Qt::ControlModifier) ? uint64_t(1) << 33 : 0);
            return sink_(action);
        });
        if (status != UE_OK) QApplication::beep();
        event->accept();
        return;
    }
    if (event->matches(QKeySequence::SelectAll)) {
        action(UE_ACTION_SELECT_ALL);
        event->accept();
        return;
    }
    if (event->matches(QKeySequence::Copy)) {
        action(UE_ACTION_COPY);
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

namespace uniedit {
ue_status BigFileView::scroll(uint64_t offset, uint64_t xOffset) {
    if (loading_) return UE_BUSY;
    if (offset > textBytes_) return UE_INVALID;
    if (xOffset > uint64_t(std::numeric_limits<int>::max())) return UE_RESOURCE;
    uint64_t at = 0;
    for (size_t index = 0; index < fragments_.size(); ++index) {
        const auto &text = fragments_[index].text;
        if (offset < at + uint64_t(text.size()) || index + 1 == fragments_.size()) {
            const auto local = offset - at;
            if (local < uint64_t(text.size()) && (uint8_t(text[qsizetype(local)]) & 0xc0) == 0x80) return UE_INVALID;
            verticalScrollBar()->setValue(int(index));
            horizontalScrollBar()->setRange(0, std::max(horizontalScrollBar()->maximum(), int(xOffset)));
            horizontalScrollBar()->setValue(int(xOffset));
            viewport()->update();
            return UE_OK;
        }
        at += uint64_t(text.size());
    }
    return UE_OK;
}
} // namespace uniedit

namespace uniedit {
int BigFileView::gutterWidth() const {
    return fontMetrics().horizontalAdvance(QStringLiteral("18446744073709551615 ↪ "));
}
uint64_t BigFileView::hitPosition(const QPoint &point) const {
    if (fragments_.empty()) return 0;
    const auto row = std::min(fragments_.size()-1,size_t(verticalScrollBar()->value())+
        size_t(std::max(0,point.y())/lineHeight()));
    uint64_t offset = 0;
    for(size_t index=0;index<row;++index) offset += uint64_t(fragments_[index].text.size());
    QString text=QString::fromUtf8(fragments_[row].text);
    while(text.endsWith(QChar('\n'))||text.endsWith(QChar('\r')))text.chop(1);
    QTextLayout layout(text,font());
    layout.beginLayout();auto line=layout.createLine();
    if(line.isValid())line.setLineWidth(10000000);
    layout.endLayout();
    int cursor=line.isValid()?line.xToCursor(point.x()+horizontalScrollBar()->value()-gutterWidth()):0;
    cursor=std::clamp(cursor,0,int(text.size()));
    // Курсор Qt не может расколоть UTF-16 surrogate пару при переводе в UTF-8.
    if(cursor>0&&cursor<text.size()&&text[cursor].isLowSurrogate()&&text[cursor-1].isHighSurrogate())--cursor;
    return offset+uint64_t(text.left(cursor).toUtf8().size());
}
void BigFileView::sendSelection() noexcept {
    const auto status=guarded([&]()->ue_status{
        ue_event event{};event.kind=UE_EVENT_ACTION;
        event.arg0=pendingKind_;event.arg1=pendingSelection_;
        if(pendingKind_==UE_ACTION_SELECT_POSITION){
            uint64_t first=0;
            for(size_t i=0;i<size_t(verticalScrollBar()->value())&&i<fragments_.size();++i)first+=uint64_t(fragments_[i].text.size());
            event.arg1|=first<<32;
        }
        return sink_(event);
    });
    if(status==UE_BUSY)selectionTimer_.start(20);
    else if(status==UE_OK&&selecting_&&pendingKind_==UE_ACTION_NAVIGATE)selectionTimer_.start(100);
    else if(status!=UE_OK)QApplication::beep();
}
void BigFileView::mousePressEvent(QMouseEvent *event){
    if(event->button()!=Qt::LeftButton){QAbstractScrollArea::mousePressEvent(event);return;}
    setFocus();selecting_=true;selectionTimer_.stop();
    pendingKind_=UE_ACTION_SELECT_POSITION;
    pendingSelection_=hitPosition(event->position().toPoint())|
        ((event->modifiers()&Qt::ShiftModifier)?uint64_t(1)<<63:0);
    sendSelection();event->accept();
}
void BigFileView::mouseMoveEvent(QMouseEvent *event){
    if(!selecting_){QAbstractScrollArea::mouseMoveEvent(event);return;}
    const auto point=event->position().toPoint();
    if(point.y()<0||point.y()>=viewport()->height()){
        pendingKind_=UE_ACTION_NAVIGATE;
        pendingSelection_=uint64_t(point.y()<0?Qt::Key_PageUp:Qt::Key_PageDown)|(uint64_t(1)<<32);
    }else{
        pendingKind_=UE_ACTION_SELECT_POSITION;
        pendingSelection_=hitPosition(point)|(uint64_t(1)<<63);
    }
    if(!selectionTimer_.isActive())selectionTimer_.start(20);
    event->accept();
}
void BigFileView::mouseReleaseEvent(QMouseEvent *event){
    if(event->button()!=Qt::LeftButton||!selecting_){QAbstractScrollArea::mouseReleaseEvent(event);return;}
    selecting_=false;selectionTimer_.stop();
    const auto target=hitPosition(event->position().toPoint());
    if(pendingKind_!=UE_ACTION_SELECT_POSITION||uint32_t(pendingSelection_)!=target){
        pendingKind_=UE_ACTION_SELECT_POSITION;pendingSelection_=target|(uint64_t(1)<<63);sendSelection();
    }
    event->accept();
}
} // namespace uniedit
