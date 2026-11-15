#include "big_file_view.h"
#include "ScintillaEditBase.h"
#include "byte_display.h"
#include "terminal_theme.h"
#include "bridge_internal.h"
#include "view_layout.h"
#include "actions.h"
#include <QApplication>
#include <QCloseEvent>
#include <QKeyEvent>
#include <QMouseEvent>
#include <QPainter>
#include <QScrollBar>
#include <QWheelEvent>
#include <QTextCharFormat>
#include <QTextLayout>
#include <cstring>
#include <limits>

namespace uniedit {
namespace {
/** pageBudget/fragmentBudget ограничивают resident страницу/фрагмент, fragmentCost/pageCost учитывают overhead. */
constexpr uint64_t pageBudget = 4 * 1024 * 1024, fragmentBudget = 64 * 1024, fragmentCost = 512,
                   pageCost = 1024;
/** shownBytes — длина фрагмента без завершающих CR/LF: конец строки не рисуется мнемоникой. */
qsizetype shownBytes(const QByteArray &text) {
    auto size = text.size();
    while (size && (text[size - 1] == '\n' || text[size - 1] == '\r'))
        --size;
    return size;
}
} // namespace
BigFileView::BigFileView(NativeEventSink sink) : sink_(std::move(sink)) {
    setFont(terminalFont());
    setWindowTitle(QStringLiteral("UniEdit"));
    resize(960, 640);
    setFocusPolicy(Qt::StrongFocus);
    createWrappedEditor();
    selectionTimer_.setSingleShot(true);
    selectionTimer_.setInterval(20);
    connect(&selectionTimer_, &QTimer::timeout, this, [this] { sendSelection(); });
    QObject::connect(verticalScrollBar(), &QScrollBar::valueChanged, viewport(),
                     qOverload<>(&QWidget::update));
    QObject::connect(horizontalScrollBar(), &QScrollBar::valueChanged, viewport(),
                     qOverload<>(&QWidget::update));
    for (auto *bar : {verticalScrollBar(), horizontalScrollBar()}) {
        connect(bar, &QScrollBar::sliderPressed, this, [this] { pauseAutoScroll(); });
        connect(bar, &QScrollBar::actionTriggered, this, [this](int) { pauseAutoScroll(); });
    }
}
int BigFileView::lineHeight() const { return std::max(1, fontMetrics().height()); }
void BigFileView::changeEvent(QEvent *event) {
    QAbstractScrollArea::changeEvent(event);
    if (event->type() != QEvent::FontChange) return;
    wrapMarginFirst_ = -1;
    if (wrap_) updateWrappedMargin();
    updateScroll();
    viewport()->update();
}
void BigFileView::beginPage() {
    selectionTimer_.stop();
    // Локальная мышиная позиция принадлежит прежней карте; глобальная клавиша
    // может быть повторена после Finish с новым binding.
    if (pendingKind_ == UE_ACTION_SELECT_POSITION) selectionRetry_ = false;
    // Одна старая и одна новая страница: загрузка не меняет ни одного pixel
    // показанного документа. Неуспешный draft можно заменить следующим Begin.
    std::vector<Fragment>().swap(draft_);
    draftBytes_ = 0;
    loading_ = true;
}
uint64_t BigFileView::pageBytes() const {
    // Оценка включает текст/стили и запас на layout производной bounded проекции.
    return fragmentPageBytes() + (wrap_ ? textBytes_ * 4 +
        uint64_t(wrapEditor_->send(SCI_GETLINECOUNT)) * 32 : 0);
}
uint64_t BigFileView::fragmentPageBytes() const {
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
    // Фрагмент — любые байты проекции: недопустимые paintEvent рисует блоками xHH.
    if (text.isEmpty() || uint64_t(text.size()) > fragmentBudget || offset != draftBytes_ ||
        (flags & ~uint64_t(7)))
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
    selectionAnchor_ = selectionCaret_ = 0;
    draftBytes_ = styleBytes_ = maxPaintBytes_ = 0;
    loading_ = false;
    selectionTimer_.stop();
    if (pendingKind_ == UE_ACTION_SELECT_POSITION) selecting_ = false;
    if (selectionRetry_ && pendingKind_ != UE_ACTION_SELECT_POSITION) selectionTimer_.start(0);
    else if (selecting_ && pendingKind_ == UE_ACTION_NAVIGATE) selectionTimer_.start(100);
    horizontalScrollBar()->setRange(0, 0);
    verticalScrollBar()->setValue(0);
    updateScroll();
    if (wrap_) loadWrappedPage();
    viewport()->update();
    return UE_OK;
}
ue_status BigFileView::setSelection(uint64_t start, uint64_t end) {
    if (loading_)
        return UE_BUSY;
    if (start > textBytes_ || end > textBytes_)
        return UE_INVALID;
    // Граница определяется правилами Go: каждый недопустимый байт — отдельная единица,
    // включая байты продолжения вне корректной последовательности.
    const auto boundary = [&](uint64_t offset) {
        for (const auto &fragment : fragments_) {
            if (offset <= uint64_t(fragment.text.size()))
                return unitStart(fragment.text, int(offset)) == int(offset);
            offset -= uint64_t(fragment.text.size());
        }
        return offset == 0;
    };
    if (!boundary(start) || !boundary(end))
        return UE_INVALID;
    selectionAnchor_ = start;
    selectionCaret_ = end;
    selectionStart_ = std::min(start, end);
    selectionEnd_ = std::max(start, end);
    selected_ = true;
    if (wrap_) {
        wrapUpdating_ = true;
        wrapEditor_->send(SCI_SETSEL, start, end);
        rememberWrappedSelection();
        wrapUpdating_ = false;
    }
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
    if (wrapEditor_) wrapEditor_->setGeometry(viewport()->rect());
    if (wrap_) { wrapMarginFirst_ = -1; updateWrappedMargin(); }
    updateScroll();
}
void BigFileView::paintEvent(QPaintEvent *) {
    if (wrap_) return;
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
            // Экранный текст строит byte_display: управляющие символы — мнемоники,
            // недопустимые байты — блоки xHH; карта utf16 переводит байтовые границы.
            const auto visible = shownBytes(fragment.text);
            const auto shown =
                displayBytes(QByteArray::fromRawData(fragment.text.constData(), visible));
            const QString &text = shown.text;
            const int width = fontMetrics().horizontalAdvance(text);
            horizontalScrollBar()->setRange(
                0, std::max(horizontalScrollBar()->maximum(),
                            width - std::max(1, viewport()->width() - gutter)));
            painter.save();
            painter.setClipRect(gutter, 0, std::max(0, viewport()->width() - gutter),
                                viewport()->height());
            painter.setPen(palette().text().color());
            if ((themeReady_ && !fragment.roles.isEmpty()) || selected || !shown.blobs.isEmpty()) {
                QTextLayout layout(text, font());
                QList<QTextLayout::FormatRange> formats;
                // Проход по карте utf16 линейный: подсчёт QString(prefix) для каждого
                // run дал бы O(n²) на чередующихся стилях длинной строки.
                int runStart = 0;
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
                // Роль единицы — роль её первого байта; roles покрывает весь фрагмент.
                if (themeReady_ && !fragment.roles.isEmpty()) {
                    for (qsizetype byte = 0; byte < visible; ++byte) {
                        const int utf16 = shown.utf16[size_t(byte)];
                        const auto next = uint8_t(fragment.roles[byte]);
                        if (utf16 < 0 || next == role)
                            continue;
                        addFormat(utf16);
                        role = next;
                    }
                    addFormat(int(text.size()));
                }
                // Блоки инвертированы, как представления Scintilla вида Blob; выделение
                // добавляется позже и перекрывает их.
                for (const auto &blob : shown.blobs) {
                    QTextCharFormat inverted;
                    inverted.setBackground(palette().text());
                    inverted.setForeground(palette().base());
                    formats.push_back({blob.first, blob.second - blob.first, inverted});
                }
                if (selected) {
                    // Концы выделения — границы единиц (setSelection), CR/LF не показываются.
                    const auto start = std::min<uint64_t>(
                        std::max(selectionStart_, fragmentOffset) - fragmentOffset, visible);
                    const auto end = std::min<uint64_t>(
                        std::min(selectionEnd_, fragmentEnd) - fragmentOffset, visible);
                    const int first = shown.utf16[size_t(start)];
                    const int last = shown.utf16[size_t(end)];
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
    selectionTimer_.stop();
    selecting_ = false;
    pendingKind_ = kind;
    pendingSelection_ = uint64_t(verticalScrollBar()->value());
    sendSelection();
}
void BigFileView::keyPressEvent(QKeyEvent *event) {
    if (event->key() >= Qt::Key_Home && event->key() <= Qt::Key_PageDown) {
        selectionTimer_.stop();
        selecting_ = false;
        pendingKind_ = UE_ACTION_NAVIGATE;
        pendingSelection_ = uint64_t(event->key()) |
                ((event->modifiers() & Qt::ShiftModifier) ? uint64_t(1) << 32 : 0) |
                ((event->modifiers() & Qt::ControlModifier) ? uint64_t(1) << 33 : 0);
        sendSelection();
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
void BigFileView::pauseAutoScroll() {
    if (!property("uniedit-autoscroll").toBool()) return;
    setProperty("uniedit-autoscroll", false);
    selectionTimer_.stop();
    selecting_ = false;
    pendingKind_ = UE_ACTION_AUTOSCROLL;
    pendingSelection_ = 2; // Явное выключение, не toggle при повторе UE_BUSY.
    sendSelection();
}
void BigFileView::wheelEvent(QWheelEvent *event) {
    pauseAutoScroll();
    const auto delta = event->angleDelta().y();
    if (delta < 0 && verticalScrollBar()->value() == verticalScrollBar()->maximum()) {
        action(UE_ACTION_NEXT_PAGE); event->accept(); return;
    }
    if (delta > 0 && !verticalScrollBar()->value()) {
        action(UE_ACTION_PREVIOUS_PAGE); event->accept(); return;
    }
    QAbstractScrollArea::wheelEvent(event);
}
} // namespace uniedit

namespace uniedit {
ue_status BigFileView::scroll(uint64_t offset, uint64_t xOffset) {
    if (loading_) return UE_BUSY;
    if (offset > textBytes_) return UE_INVALID;
    if (xOffset > uint64_t(std::numeric_limits<int>::max())) return UE_RESOURCE;
    if (wrap_) {
        scrollEditorViewport(wrapEditor_, offset, 0);
        return UE_OK;
    }
    uint64_t at = 0;
    for (size_t index = 0; index < fragments_.size(); ++index) {
        const auto &text = fragments_[index].text;
        if (offset < at + uint64_t(text.size()) || index + 1 == fragments_.size()) {
            const auto local = offset - at;
            // Граница по правилам Go: недопустимый байт продолжения — отдельная единица.
            if (local < uint64_t(text.size()) && unitStart(text, int(local)) != int(local)) return UE_INVALID;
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
    // Размер задают только видимые номера, а не полный диапазон uint64.
    // Поле строковых команд при необходимости задаёт дополнительный минимум.
    int width = fontMetrics().horizontalAdvance(QStringLiteral("?"));
    const auto first = size_t(verticalScrollBar()->value());
    const auto count = size_t((viewport()->height() + lineHeight() - 1) / lineHeight());
    const auto last = std::min(fragments_.size(), first + count);
    for (size_t index = first; index < last; ++index) {
        const auto &fragment = fragments_[index];
        QString label = fragment.line ? QString::number(fragment.line) : QStringLiteral("?");
        if (fragment.flags & 4) label = QStringLiteral("…");
        if (fragment.flags & 1) label += QStringLiteral(" ↪");
        width = std::max(width, fontMetrics().horizontalAdvance(label));
    }
    const auto prefix = property("uniedit-prefix-columns").toInt();
    width = std::max(width, prefix * fontMetrics().horizontalAdvance(QLatin1Char('M')));
    return width + 8;
}
uint64_t BigFileView::hitPosition(const QPoint &point) const {
    if (fragments_.empty()) return 0;
    const auto row = std::min(fragments_.size()-1,size_t(verticalScrollBar()->value())+
        size_t(std::max(0,point.y())/lineHeight()));
    uint64_t offset = 0;
    for(size_t index=0;index<row;++index) offset += uint64_t(fragments_[index].text.size());
    const auto &bytes=fragments_[row].text;
    const auto shown=displayBytes(QByteArray::fromRawData(bytes.constData(),shownBytes(bytes)));
    QTextLayout layout(shown.text,font());
    layout.beginLayout();auto line=layout.createLine();
    if(line.isValid())line.setLineWidth(10000000);
    layout.endLayout();
    int cursor=line.isValid()?line.xToCursor(point.x()+horizontalScrollBar()->value()-gutterWidth()):0;
    cursor=std::clamp(cursor,0,int(shown.text.size()));
    // Курсор внутри суррогатной пары или мнемоники не является границей Go: берётся
    // ближайшая байтовая граница по карте utf16.
    size_t byte=0;
    for(size_t at=0;at<shown.utf16.size();++at){
        if(shown.utf16[at]<0)continue;
        if(shown.utf16[at]<=cursor){byte=at;continue;}
        if(shown.utf16[at]-cursor<cursor-shown.utf16[byte])byte=at;
        break;
    }
    return offset+uint64_t(byte);
}
void BigFileView::sendSelection() noexcept {
    const auto status=guarded([&]()->ue_status{
        ue_event event{};event.kind=UE_EVENT_ACTION;
        event.arg0=pendingKind_;event.arg1=pendingSelection_;
        if(pendingKind_==UE_ACTION_SELECT_POSITION){
            const uint64_t first = wrap_ ? editorViewportOffset(wrapEditor_) : fragmentViewportOffset();
            event.arg1|=first<<32;
        }
        if (wrap_) {
            event.request_id = wrapSerial_;
            const auto status = captureEditorState(wrapEditor_, event.payload_handle);
            if (status != UE_OK) return status;
        }
        const auto status = sink_(event);
        if (status != UE_OK && event.payload_handle) ue_payload_free(event.payload_handle);
        return status;
    });
    selectionRetry_ = status == UE_BUSY;
    if(selectionRetry_)selectionTimer_.start(20);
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
