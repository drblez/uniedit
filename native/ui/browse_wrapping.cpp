#include "big_file_view.h"
#include "ScintillaEditBase.h"
#include "actions.h"
#include "bridge_internal.h"
#include "terminal_theme.h"
#include "view_layout.h"
#include <QKeyEvent>
#include <QMouseEvent>
#include <QWheelEvent>
#include <QScrollBar>
#include <QScopedValueRollback>
#include <QtEndian>
#include <algorithm>

namespace uniedit {
void BigFileView::createWrappedEditor() {
    auto *editor = new ScintillaEditBase(viewport());
    wrapEditor_ = editor;
    editor->setObjectName(QStringLiteral("uniedit-browse-wrapped"));
    editor->send(SCI_SETCODEPAGE, SC_CP_UTF8);
    applyTerminalEditorStyle(editor);
    editor->send(SCI_SETTABWIDTH, 4);
    editor->send(SCI_SETUNDOCOLLECTION, false);
    editor->send(SCI_SETREADONLY, true);
    editor->send(SCI_SETMARGINTYPEN, 0, SC_MARGIN_RTEXT);
    for (int margin = 1; margin < 5; ++margin) editor->send(SCI_SETMARGINWIDTHN, margin, 0);
    editor->send(SCI_SETMARGINLEFT, 0, 0);
    editor->send(SCI_SETMARGINRIGHT, 0, 0);
    editor->send(SCI_SETHSCROLLBAR, false);
    editor->hide();
    editor->setContextMenuPolicy(Qt::NoContextMenu);
    editor->installEventFilter(this);
    editor->viewport()->installEventFilter(this);
    for (auto *bar : {editor->verticalScrollBar(), editor->horizontalScrollBar()}) {
        connect(bar, &QScrollBar::sliderPressed, this, [this] { if (wrap_ && !wrapUpdating_) pauseAutoScroll(); });
        connect(bar, &QScrollBar::actionTriggered, this, [this](int) { if (wrap_ && !wrapUpdating_) pauseAutoScroll(); });
    }
    connect(editor, &ScintillaEditBase::updateUi, this, [this](Scintilla::Update) {
        if (!wrap_ || wrapUpdating_) return;
        updateWrappedMargin();
        const auto anchor = uint64_t(wrapEditor_->send(SCI_GETANCHOR));
        const auto caret = uint64_t(wrapEditor_->send(SCI_GETCURRENTPOS));
        if (anchor == wrapAnchor_ && caret == wrapCaret_) return;
        wrapAnchor_ = anchor; wrapCaret_ = caret; ++wrapSerial_;
        pendingKind_ = UE_ACTION_SELECT_POSITION;
        pendingSelection_ = caret | (anchor != caret ? uint64_t(1) << 63 : 0);
        sendSelection();
    });
}
ScintillaEditBase *BigFileView::wrappedEditor() const {
    return wrap_ ? wrapEditor_.data() : nullptr;
}
void BigFileView::rememberWrappedSelection() {
    wrapAnchor_ = uint64_t(wrapEditor_->send(SCI_GETANCHOR));
    wrapCaret_ = uint64_t(wrapEditor_->send(SCI_GETCURRENTPOS));
}
uint64_t BigFileView::fragmentViewportOffset() const {
    uint64_t offset = 0;
    for (size_t index = 0; index < fragments_.size() &&
         index < size_t(verticalScrollBar()->value()); ++index)
        offset += uint64_t(fragments_[index].text.size());
    return offset;
}
uint64_t BigFileView::sourceLineAt(uint64_t offset) const {
    for (const auto &fragment : fragments_) {
        if (offset < uint64_t(fragment.text.size()))
            return fragment.flags & 4 ? 0 : fragment.line;
        offset -= uint64_t(fragment.text.size());
    }
    return 0;
}
QString BigFileView::numberLabelAt(uint64_t offset) const {
    for (const auto &fragment : fragments_) {
        if (offset < uint64_t(fragment.text.size())) {
            QString label = fragment.line ? QString::number(fragment.line) : QStringLiteral("?");
            if (fragment.flags & 4) label = QStringLiteral("…");
            if (fragment.flags & 1) label += QStringLiteral(" ↪");
            return label;
        }
        offset -= uint64_t(fragment.text.size());
    }
    return {};
}
int BigFileView::rulerInset() const {
    return wrap_ ? int(wrapEditor_->send(SCI_GETMARGINWIDTHN, 0)) : gutterWidth();
}
void BigFileView::setNumberPrefixColumns(int columns) {
    columns = std::clamp(columns, 0, 64);
    if (property("uniedit-prefix-columns").toInt() == columns) return;
    setProperty("uniedit-prefix-columns", columns);
    wrapMarginFirst_ = -1;
    if (wrap_) updateWrappedMargin();
    viewport()->update();
}
void BigFileView::loadWrappedPage() {
    QScopedValueRollback<bool> updating(wrapUpdating_, true);
    auto *editor = wrapEditor_.data();
    editor->setUpdatesEnabled(false);
    // Новый Document освобождает прежний gap buffer; размер ограничен страницей.
    const auto document = editor->send(SCI_CREATEDOCUMENT, 0, 0);
    editor->send(SCI_SETDOCPOINTER, 0, document);
    configureEditorEndings(editor);
    editor->send(SCI_RELEASEDOCUMENT, 0, document);
    editor->send(SCI_SETUNDOCOLLECTION, false);
    editor->send(SCI_SETREADONLY, false);
    uint64_t offset = 0;
    sptr_t previous = -1;
    for (const auto &fragment : fragments_) {
        editor->sends(SCI_ADDTEXT, fragment.text.size(), fragment.text.constData());
        const auto line = editor->send(SCI_LINEFROMPOSITION, offset);
        if (line != previous) {
            QString label = fragment.line ? QString::number(fragment.line) : QStringLiteral("?");
            if (fragment.flags & 4) label = QStringLiteral("…");
            if (fragment.flags & 1) label += QStringLiteral(" ↪");
            const auto bytes = label.toUtf8();
            editor->sends(SCI_MARGINSETTEXT, line, bytes.constData());
            editor->send(SCI_MARGINSETSTYLE, line, STYLE_LINENUMBER);
            previous = line;
        }
        offset += uint64_t(fragment.text.size());
    }
    editor->send(SCI_SETREADONLY, true);
    editor->send(SCI_EMPTYUNDOBUFFER);
    editor->send(SCI_SETWRAPMODE, SC_WRAP_CHAR);
    if (themeReady_) {
        applyEditorPalette(editor, palette_);
        offset = 0;
        for (const auto &fragment : fragments_) {
            if (!fragment.roles.isEmpty())
                applyEditorRoles(editor, offset, fragment.roles, textBytes_);
            offset += uint64_t(fragment.text.size());
        }
    }
    editor->send(SCI_SETSEL, selectionAnchor_, selectionCaret_);
    rememberWrappedSelection();
    wrapMarginFirst_ = -1;
    updateWrappedMargin();
    editor->setUpdatesEnabled(true);
}
void BigFileView::updateWrappedMargin() {
    if (!wrapEditor_) return;
    QScopedValueRollback<bool> updating(wrapUpdating_, true);
    auto *editor = wrapEditor_.data();
    const auto first = editor->send(SCI_GETFIRSTVISIBLELINE);
    const auto firstLine = editor->send(SCI_DOCLINEFROMVISIBLE, first);
    const auto rows = editor->viewport()->height() /
                      std::max<sptr_t>(1, editor->send(SCI_TEXTHEIGHT, 0)) + 1;
    const auto lines = editor->send(SCI_GETLINECOUNT);
    int width = fontMetrics().horizontalAdvance(QStringLiteral("?"));
    for (sptr_t row = 0; row < rows; ++row) {
        const auto line = editor->send(SCI_DOCLINEFROMVISIBLE, first + row);
        if (line < 0 || line >= lines) break;
        const auto label = numberLabelAt(uint64_t(editor->send(SCI_POSITIONFROMLINE, line)));
        width = std::max(width, fontMetrics().horizontalAdvance(label));
    }
    width = std::max(width, property("uniedit-prefix-columns").toInt() *
                              fontMetrics().horizontalAdvance(QLatin1Char('M')));
    width += 8;
    // Изменение ширины вызывает reflow: в пределах того же верхнего document-line
    // не сужаем margin повторно, иначе граница 9/10 может бесконечно колебаться.
    if (firstLine == wrapMarginFirst_)
        width = std::max(width, int(editor->send(SCI_GETMARGINWIDTHN, 0)));
    wrapMarginFirst_ = firstLine;
    if (editor->send(SCI_GETMARGINWIDTHN, 0) != width)
        editor->send(SCI_SETMARGINWIDTHN, 0, width);
}
ue_status BigFileView::setWrapEnabled(bool enabled) {
    if (enabled == wrap_) return UE_OK;
    return guarded([&]() -> ue_status {
        const auto top = wrap_ ? editorViewportOffset(wrapEditor_) : fragmentViewportOffset();
        QScopedValueRollback<bool> updating(wrapUpdating_, true);
        if (enabled) {
            loadWrappedPage();
            wrap_ = true;
            setHorizontalScrollBarPolicy(Qt::ScrollBarAlwaysOff);
            setVerticalScrollBarPolicy(Qt::ScrollBarAlwaysOff);
            wrapEditor_->setGeometry(viewport()->rect());
            wrapEditor_->show();
            setFocusProxy(wrapEditor_);
            scrollEditorViewport(wrapEditor_, top, 0);
        } else {
            selectionAnchor_ = wrapAnchor_;
            selectionCaret_ = wrapCaret_;
            selectionStart_ = std::min(wrapAnchor_, wrapCaret_);
            selectionEnd_ = std::max(wrapAnchor_, wrapCaret_);
            wrap_ = false;
            wrapEditor_->hide();
            setFocusProxy(nullptr);
            setHorizontalScrollBarPolicy(Qt::ScrollBarAsNeeded);
            setVerticalScrollBarPolicy(Qt::ScrollBarAsNeeded);
            updateScroll();
            scroll(top, 0);
            const auto document = wrapEditor_->send(SCI_CREATEDOCUMENT, 0, 0);
            wrapEditor_->send(SCI_SETDOCPOINTER, 0, document);
            wrapEditor_->send(SCI_RELEASEDOCUMENT, 0, document);
        }
        viewport()->update();
        return UE_OK;
    });
}
ue_status BigFileView::captureWrapped(ue_event &reply) const {
    reply.arg1 = wrap_;
    reply.arg0 = wrapSerial_;
    if (!wrap_) {
        uint8_t bytes[32]{};
        const uint64_t values[] = {selectionAnchor_, selectionCaret_, fragmentViewportOffset(), uint64_t(horizontalScrollBar()->value())};
        for (int i = 0; i < 4; ++i) qToLittleEndian<quint64>(values[i], bytes + i * 8);
        return ue_payload_create(bytes, sizeof(bytes), &reply.payload_handle);
    }
    return captureEditorState(wrapEditor_, reply.payload_handle);
}
ue_status BigFileView::navigateWrapped(uint32_t key, uint64_t modifiers, ue_event &reply) {
    if (!wrap_ || modifiers & ~uint64_t(3)) return UE_INVALID;
    QScopedValueRollback<bool> updating(wrapUpdating_, true);
    Qt::KeyboardModifiers flags;
    if (modifiers & 1) flags |= Qt::ShiftModifier;
    if (modifiers & 2) flags |= Qt::ControlModifier;
    QKeyEvent event(QEvent::KeyPress, int(key), flags);
    QCoreApplication::sendEvent(wrapEditor_, &event);
    ++wrapSerial_;
    rememberWrappedSelection();
    return captureWrapped(reply);
}
bool BigFileView::eventFilter(QObject *watched, QEvent *event) {
    if (!wrap_ || wrapUpdating_ ||
        (watched != wrapEditor_ && watched != wrapEditor_->viewport()))
        return QAbstractScrollArea::eventFilter(watched, event);
    if (event->type() == QEvent::MouseButtonPress &&
        static_cast<QMouseEvent *>(event)->button() == Qt::LeftButton) {
        // Нажатие на уже имеющуюся локальную позицию тоже может снимать глобальное
        // выделение за пределами страницы. После обработки Qt читаем полный снимок.
        QTimer::singleShot(0, this, [this] {
            if (!wrap_) return;
            rememberWrappedSelection();
            ++wrapSerial_;
            pendingKind_ = UE_ACTION_SELECT_POSITION;
            pendingSelection_ = wrapCaret_ | (wrapAnchor_ != wrapCaret_ ? uint64_t(1) << 63 : 0);
            sendSelection();
        });
        return false;
    }
    if (event->type() == QEvent::Wheel) {
        pauseAutoScroll();
        const auto delta = static_cast<QWheelEvent *>(event)->angleDelta().y();
        const auto *scroll = wrapEditor_->verticalScrollBar();
        if (delta < 0 && scroll->value() == scroll->maximum()) {
            action(UE_ACTION_NEXT_PAGE); return true;
        }
        if (delta > 0 && !scroll->value()) {
            action(UE_ACTION_PREVIOUS_PAGE); return true;
        }
        return false;
    }
    if (event->type() != QEvent::KeyPress && event->type() != QEvent::ShortcutOverride)
        return QAbstractScrollArea::eventFilter(watched, event);
    auto *key = static_cast<QKeyEvent *>(event);
    const bool navigation = key->key() >= Qt::Key_Home && key->key() <= Qt::Key_PageDown;
    uint64_t kind = 0;
    if (key->matches(QKeySequence::SelectAll)) kind = UE_ACTION_SELECT_ALL;
    if (key->matches(QKeySequence::Copy)) kind = UE_ACTION_COPY;
    if (key->matches(QKeySequence::Save)) kind = UE_ACTION_SAVE;
    if (!navigation && !kind) return false;
    event->accept();
    if (event->type() == QEvent::ShortcutOverride) return true;
    if (!navigation) { action(kind); return true; }
    // Та же ограниченная очередь, что и у мыши: при UE_BUSY сохраняется только
    // последний шаг, исключение не пересекает обработчик Qt-события.
    selectionTimer_.stop();
    selecting_ = false;
    pendingKind_ = UE_ACTION_NAVIGATE;
    pendingSelection_ = uint32_t(key->key());
    if (key->modifiers() & Qt::ShiftModifier) pendingSelection_ |= uint64_t(1) << 32;
    if (key->modifiers() & Qt::ControlModifier) pendingSelection_ |= uint64_t(1) << 33;
    sendSelection();
    return true;
}
}
