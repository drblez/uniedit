#include "scintilla_view.h"
#include "terminal_theme.h"
#include "ScintillaEditBase.h"
#include "actions.h"
#include "big_file_view.h"
#include "bridge_internal.h"
#include "edit_events.h"
#include "editor_styling.h"
#include "main_window.h"
#include "view_layout.h"
#include <QApplication>
#include <QClipboard>
#include <QCloseEvent>
#include <QContextMenuEvent>
#include <QDropEvent>
#include <QInputMethodEvent>
#include <QInputMethod>
#include <QKeyEvent>
#include <QKeySequence>
#include <QMimeData>
#include <QMouseEvent>
#include <QTimer>
#include <QtEndian>
#include <algorithm>
#include <deque>
#include <functional>
#include <limits>

namespace uniedit {
namespace {
QByteArray textRange(ScintillaEditBase *editor, sptr_t first, sptr_t last) {
    QByteArray text(last - first + 1, '\0');
    Sci_TextRangeFull range{{first, last}, text.data()};
    editor->send(SCI_GETTEXTRANGEFULL, 0, reinterpret_cast<sptr_t>(&range));
    text.chop(1);
    return text;
}
/** nativeRange проверяет, помещается ли uint64 локальный offset в signed Scintilla позицию. */
bool nativeRange(uint64_t n) { return n <= uint64_t(std::numeric_limits<sptr_t>::max()); }
/** modeValid допускает только Full/Windowed edit проекции. */
bool modeValid(uint32_t mode) { return mode == UE_FULL || mode == UE_WINDOWED; }

/** prefixMarginWidth переводит зарезервированные знаки команд в ширину поля. */
sptr_t prefixMarginWidth(ScintillaEditBase *editor) {
    const int columns = std::clamp(editor->property("uniedit-prefix-columns").toInt(), 0, 64);
    if (!columns) return 0;
    const QByteArray sample(columns, '9');
    return editor->sends(SCI_TEXTWIDTH, STYLE_LINENUMBER, sample.constData());
}

} // namespace

/** lineNumberMargin рассчитывает ширину номеров по текущему шрифту и числу строк. */
void lineNumberMargin(ScintillaEditBase *editor, ue_projection mode) {
    if (mode != UE_FULL) {
        editor->setProperty("uniedit-source-number-width", 0);
        editor->send(SCI_SETMARGINWIDTHN, 0, prefixMarginWidth(editor));
        return;
    }
    const QByteArray sample(
        QByteArray::number(qlonglong(editor->send(SCI_GETLINECOUNT))).size() + 1, '9');
    const auto natural = editor->sends(SCI_TEXTWIDTH, STYLE_LINENUMBER, sample.constData());
    editor->send(SCI_SETMARGINWIDTHN, 0, std::max(natural, prefixMarginWidth(editor)));
}

void sourceNumberMargin(ScintillaEditBase *editor, quint64 widest) {
    // Ширина берётся по наибольшему пришедшему номеру: запас на 20 цифр показывал при открытии
    // широкое поле, которое затем сжималось. Поле только растёт, чтобы текст не сдвигался
    // при переходе к окну с меньшими номерами.
    widest = std::max(widest, editor->property("uniedit-source-number-max").toULongLong());
    editor->setProperty("uniedit-source-number-max", qulonglong(widest));
    const QByteArray sample(QByteArray::number(qulonglong(widest)).size() + 1, '9');
    const auto width = editor->sends(SCI_TEXTWIDTH, STYLE_LINENUMBER, sample.constData());
    const auto natural = std::max<sptr_t>(width, editor->property("uniedit-source-number-width").toLongLong());
    editor->setProperty("uniedit-source-number-width", qlonglong(natural));
    const auto desired = std::max(natural, prefixMarginWidth(editor));
    if (desired != editor->send(SCI_GETMARGINWIDTHN, 0))
        editor->send(SCI_SETMARGINWIDTHN, 0, desired);
}

void setEditorNumberPrefixColumns(ScintillaEditBase *editor, int columns) {
    columns = std::clamp(columns, 0, 64);
    if (editor->property("uniedit-prefix-columns").toInt() == columns) return;
    editor->setProperty("uniedit-prefix-columns", columns);
    if (editor->property("uniedit-projection").toInt() == UE_FULL)
        lineNumberMargin(editor, UE_FULL);
    else
        editor->send(SCI_SETMARGINWIDTHN, 0, std::max<sptr_t>(prefixMarginWidth(editor),
            editor->property("uniedit-source-number-width").toLongLong()));
}

namespace {
/** Editor перехватывает пользовательский ввод до предварительной мутации и отправляет общий edit protocol. */
class Editor final : public ScintillaEditBase {
  public:
/** Editor заимствует document binding и создаёт child EditEvents с bounded channel. */
    Editor(NativeDocument *document, NativeEventChannel channel)
        : document_(document), sink_(channel.sendEvent) {
        setObjectName(QStringLiteral("uniedit-editor-%1").arg(document->handle));
        setProperty("uniedit-projection",int(document->mode));
        setWindowTitle(QStringLiteral("UniEdit"));
        resize(960, 640);
        send(SCI_SETCODEPAGE, SC_CP_UTF8);
        applyTerminalEditorStyle(this);
        send(SCI_SETTABWIDTH, 4);
        send(SCI_SETUNDOCOLLECTION, false);
        send(SCI_SETMARGINTYPEN, 0, SC_MARGIN_NUMBER);
        lineNumberMargin(this, document->mode);
        send(SCI_SETCARETLINEVISIBLE, true);
        send(SCI_SETREADONLY, true);
        setAcceptDrops(true);
        edits_ = std::make_unique<EditEvents>(this, *document, std::move(channel));
        connect(this, &ScintillaEditBase::updateUi, this, [this] { highlightBraces(); });
        inputRetry_.setInterval(10);
        QObject::connect(&inputRetry_, &QTimer::timeout, this, [this] { drainInput(); });
    }
    void resolveProposal(bool accepted = false) {
        if (accepted)
            edits_->acknowledge();
        else {
            edits_->abortProduction();
            // Resolve/перепроекция отменяет показ preview. Исходные callbacks
            // ещё owned: после восстановления они применятся ровно один раз.
            for (auto &input : pendingInput_)
                input.previewed = false;
        }
    }
    /** expectedLength исключает ещё не принятый Go предварительный ввод. */
    uint64_t expectedLength() const { return edits_->expectedLength(); }
    /** resumeInput будит очередь сразу после разрешения Go, без ожидания retry tick. */
    void resumeInput(bool completed = true) {
        if (completed)
            actionPending_ = false;
        QTimer::singleShot(0, this, [this] { drainInput(); });
    }
    /** queueAction сохраняет порядок «набор → действие → следующий набор». */
    void queueAction(std::function<ue_status()> sendAction, bool barrier = true) {
        deferInput([this, sendAction = std::move(sendAction), barrier] {
            if (document_->pendingSeq || document_->loading || actionPending_)
                return false;
            // После ACCEPT Go ещё завершает предыдущую правку. Следующее
            // действие допускает только её SetInput, иначе его собственный
            // барьер снимался запоздалым ответом предыдущего задания.
            if (!document_->inputEnabled && document_->inputPermitted)
                return false;
            const auto status = sendAction();
            if (status == UE_BUSY)
                return false;
            if (status == UE_OK && barrier) {
                actionPending_ = true;
                document_->inputEnabled = false;
            }
            return true;
        });
    }
    /** paste передаёт producer байты проекции из kProjectionMime, если clipboard
     * заполнен копированием uniedit с недопустимыми единицами, иначе текст. */
    bool paste() {
        const auto *data = QApplication::clipboard()->mimeData();
        const auto format = QString::fromLatin1(kProjectionMime);
        if (data && data->hasFormat(format))
            return edits_->proposeBytes(data->data(format), 3);
        return edits_->proposeText(QApplication::clipboard()->text(), 3);
    }
    /** dataDone возвращает кредит только подтверждённой Go порции insert store. */
    ue_status dataDone(uint64_t seq, uint64_t offset) { return edits_->dataDone(seq, offset); }
    /** navigateLocal вызывает только базовую навигацию, не повторяя Go action. */
    void navigateLocal(int key, Qt::KeyboardModifiers modifiers) {
        QKeyEvent event(QEvent::KeyPress, key, modifiers);
        ScintillaEditBase::keyPressEvent(&event);
    }

    void textCommand(unsigned message) {
        deferInput([this, message] {
            if (property("uniedit-user-readonly").toBool() || document_->mode != UE_FULL) return true;
            if (!edits_->ready() || actionPending_) return false;
            const auto anchor = send(SCI_GETANCHOR), caret = send(SCI_GETCURRENTPOS);
            auto first = std::min(anchor, caret), last = std::max(anchor, caret);
            const bool changeCase = message == SCI_UPPERCASE || message == SCI_LOWERCASE;
            if (changeCase && first == last) return true;
            if (!changeCase) {
                auto firstLine = send(SCI_LINEFROMPOSITION, first);
                auto lastLine = send(SCI_LINEFROMPOSITION, last);
                if (last > first && last == send(SCI_POSITIONFROMLINE, lastLine)) --lastLine;
                if (message == SCI_MOVESELECTEDLINESUP && firstLine > 0) --firstLine;
                if (message == SCI_MOVESELECTEDLINESDOWN) ++lastLine;
                first = send(SCI_POSITIONFROMLINE, firstLine);
                const auto next = send(SCI_POSITIONFROMLINE, lastLine + 1);
                last = next < 0 ? send(SCI_GETLENGTH) : next;
            }
            const auto original = textRange(this, first, last);
            // EditEvents::modified допускает только смежные изменения. Команда
            // работает на копии затронутых строк и публикует одну замену.
            ScintillaEditBase scratch;
            scratch.send(SCI_SETCODEPAGE, SC_CP_UTF8);
            scratch.send(SCI_SETUNDOCOLLECTION, false);
            scratch.send(SCI_SETTABWIDTH, send(SCI_GETTABWIDTH));
            scratch.send(SCI_SETUSETABS, send(SCI_GETUSETABS));
            scratch.send(SCI_SETEOLMODE, send(SCI_GETEOLMODE));
            scratch.send(SCI_ADDTEXT, original.size(), reinterpret_cast<sptr_t>(original.constData()));
            scratch.send(SCI_SETSEL, anchor - first, caret - first);
            const bool indent = message == SCI_TAB || message == SCI_BACKTAB;
            const auto oldIndent = scratch.send(SCI_GETLINEINDENTPOSITION, 0);
            if (indent) scratch.send(SCI_SETSEL, 0, original.size());
            scratch.send(message);
            if (indent && anchor == caret) {
                const auto indentation = scratch.send(SCI_GETLINEINDENTPOSITION, 0);
                scratch.send(SCI_SETEMPTYSELECTION, std::max(indentation, caret - first + indentation - oldIndent));
            }
            auto replacement = textRange(&scratch, 0, scratch.send(SCI_GETLENGTH));
            if (replacement == original) return true;
            const auto nextAnchor = first + scratch.send(SCI_GETANCHOR);
            const auto nextCaret = first + scratch.send(SCI_GETCURRENTPOS);
            if (!selectionIntent()) return false;
            send(SCI_SETSEL, first, last);
            if (!edits_->proposeBytes(std::move(replacement), 3)) {
                send(SCI_SETSEL, anchor, caret);
                return false;
            }
            const auto revision = document_->projectedRevision;
            afterTextCommand_ = [this, revision, nextAnchor, nextCaret] {
                if (!edits_->ready()) return false;
                if (document_->projectedRevision == revision + 1 && document_->mode == UE_FULL && selectionIntent())
                    send(SCI_SETSEL, nextAnchor, nextCaret);
                return true;
            };
            return true;
        });
    }

  protected:
    QVariant inputMethodQuery(Qt::InputMethodQuery query) const override {
        const auto length = send(SCI_GETLENGTH), caret = send(SCI_GETCURRENTPOS),
                   anchor = send(SCI_GETANCHOR);
        if (query == Qt::ImEnabled)
            return document_->inputPermitted && !document_->loading && !document_->failedProjection;
        if (query == Qt::ImReadOnly)
            return !document_->inputPermitted;
        if (query == Qt::ImFont)
            return font();
        if (query == Qt::ImHints)
            return QVariant::fromValue(inputMethodHints());
        if (query == Qt::ImMaximumTextLength || query == Qt::ImAbsolutePosition)
            return {};
        if (query == Qt::ImInputItemClipRectangle)
            return viewport()->rect();
        if (query == Qt::ImCursorRectangle || query == Qt::ImAnchorRectangle) {
            const auto position = query == Qt::ImCursorRectangle ? caret : anchor;
            const auto line = send(SCI_LINEFROMPOSITION, uptr_t(position));
            return QRect(int(send(SCI_POINTXFROMPOSITION, 0, position)),
                         int(send(SCI_POINTYFROMPOSITION, 0, position)),
                         int(send(SCI_GETCARETWIDTH)), int(send(SCI_TEXTHEIGHT, uptr_t(line))));
        }
        if (query != Qt::ImSurroundingText && query != Qt::ImCursorPosition &&
            query != Qt::ImAnchorPosition && query != Qt::ImCurrentSelection &&
            query != Qt::ImTextBeforeCursor && query != Qt::ImTextAfterCursor)
            return QAbstractScrollArea::inputMethodQuery(query);
        // Не вызываем ScintillaEditBase::ParaUp/ParaDown: один абзац может
        // занимать весь файл. Qt получает ограниченный UTF-16 context вокруг caret.
        constexpr sptr_t limit = 64 * 1024;
        const auto selectionStart = std::min(caret, anchor), selectionEnd = std::max(caret, anchor);
        auto start = std::max<sptr_t>(0, caret - limit / 2);
        auto end = caret + std::min<sptr_t>(limit / 2, length - caret);
        if (selectionEnd - selectionStart <= limit) {
            if (selectionStart < start) {
                start = selectionStart;
                end = start + std::min(limit, length - start);
            }
            if (selectionEnd > end) {
                end = selectionEnd;
                start = std::max<sptr_t>(0, end - limit);
            }
        }
        if (start > 0)
            start = send(SCI_POSITIONAFTER, uptr_t(start - 1));
        if (end < length)
            end = send(SCI_POSITIONBEFORE, uptr_t(end + 1));
        const auto text = [&](sptr_t from, sptr_t to) {
            QByteArray bytes(qsizetype(to - from + 1), 0);
            Sci_TextRangeFull range{{Sci_Position(from), Sci_Position(to)}, bytes.data()};
            send(SCI_GETTEXTRANGEFULL, 0, reinterpret_cast<sptr_t>(&range));
            return QString::fromUtf8(bytes.constData(), qsizetype(to - from));
        };
        if (query == Qt::ImCurrentSelection) {
            // Не выдаём часть выделения за всё выделение.
            if (selectionEnd - selectionStart > limit)
                return {};
            return text(selectionStart, selectionEnd);
        }
        if (query == Qt::ImCursorPosition)
            return text(start, caret).size();
        if (query == Qt::ImAnchorPosition) {
            if (anchor < start || anchor > end)
                return {};
            return text(start, anchor).size();
        }
        if (query == Qt::ImTextBeforeCursor)
            return text(start, caret);
        if (query == Qt::ImTextAfterCursor)
            return text(caret, end);
        return text(start, end);
    }
    void keyPressEvent(QKeyEvent *event) override {
        if (document_->mode == UE_FULL && !(event->modifiers() & (Qt::ControlModifier | Qt::MetaModifier | Qt::AltModifier)) &&
            (event->key() == Qt::Key_Backtab ||
             (event->key() == Qt::Key_Tab && send(SCI_LINEFROMPOSITION, send(SCI_GETSELECTIONSTART)) !=
                                             send(SCI_LINEFROMPOSITION, send(SCI_GETSELECTIONEND))))) {
            textCommand(event->key() == Qt::Key_Backtab ? SCI_BACKTAB : SCI_TAB);
            event->accept();
            return;
        }
        uint64_t action = 0;
        if (event->matches(QKeySequence::SelectAll))
            action = UE_ACTION_SELECT_ALL;
        else if (event->matches(QKeySequence::Undo))
            action = UE_ACTION_UNDO;
        else if (event->matches(QKeySequence::Redo))
            action = UE_ACTION_REDO;
        else if (event->matches(QKeySequence::Save))
            action = UE_ACTION_SAVE;
        else if (event->matches(QKeySequence::Copy))
            action = UE_ACTION_COPY;
        else if (event->matches(QKeySequence::Cut))
            action = UE_ACTION_CUT;
        else if (event->key() == Qt::Key_F2)
            action = UE_ACTION_COMMAND;
        if (action) {
            if(property("uniedit-user-readonly").toBool() &&
               (action==UE_ACTION_UNDO || action==UE_ACTION_REDO || action==UE_ACTION_SAVE || action==UE_ACTION_CUT)) {
                event->accept();return;
            }
            if (action == UE_ACTION_COMMAND)
                queueAction([this, action] { return emitAction(action); }, false);
            else
                queueAction([this, action] { return emitAction(action); });
            event->accept();
            return;
        }
        const bool navigation = event->key() == Qt::Key_Left || event->key() == Qt::Key_Right ||
                                event->key() == Qt::Key_Up || event->key() == Qt::Key_Down ||
                                event->key() == Qt::Key_Home || event->key() == Qt::Key_End ||
                                event->key() == Qt::Key_PageUp || event->key() == Qt::Key_PageDown;
        if (navigation) {
            std::shared_ptr<QKeyEvent> key(event->clone());
            deferInput([this, key] {
                if (actionPending_ || !selectionIntent())
                    return false;
                if (document_->mode == UE_WINDOWED) {
                    uint64_t options = uint32_t(key->key());
                    if (key->modifiers() & Qt::ShiftModifier)
                        options |= uint64_t(1) << 32;
                    if (key->modifiers() & Qt::ControlModifier)
                        options |= uint64_t(1) << 33;
                    emitNavigation(options);
                } else
                    ScintillaEditBase::keyPressEvent(key.get());
                return true;
            });
            event->accept();
            return;
        }
        if (event->matches(QKeySequence::Paste)) {
            if(property("uniedit-user-readonly").toBool()){event->accept();return;}
            // Вставка при занятом канале правок откладывается, а не теряется.
            deferInput([this] { return property("uniedit-user-readonly").toBool() || (edits_->ready() && paste()); });
            event->accept();
            return;
        }
        const bool editingKey =
            event->key() == Qt::Key_Backspace || event->key() == Qt::Key_Delete ||
            event->key() == Qt::Key_Return || event->key() == Qt::Key_Enter ||
            event->key() == Qt::Key_Tab ||
            (!event->text().isEmpty() && event->text()[0].isPrint() &&
             (!(event->modifiers() & (Qt::ControlModifier | Qt::MetaModifier)) ||
              (event->modifiers() & Qt::AltModifier)));
        if (!editingKey) {
            ScintillaEditBase::keyPressEvent(event);
            return;
        }
        if(property("uniedit-user-readonly").toBool()){event->accept();return;}
        // Нажатие, пришедшееся на неподтверждённую правку, загрузку проекции,
        // ожидание разрешения ввода или занятый канал, ставится в очередь и
        // применяется по порядку: ввод не теряется.
        std::shared_ptr<QKeyEvent> key(event->clone());
        auto upper = std::max<qsizetype>(key->key() == Qt::Key_Tab ? send(SCI_GETTABWIDTH) : 8,
                                         key->text().size() * 6);
        if (property("uniedit-auto-indent").toBool() &&
            (key->key() == Qt::Key_Return || key->key() == Qt::Key_Enter)) {
            const auto line = send(SCI_LINEFROMPOSITION, send(SCI_GETCURRENTPOS));
            upper += send(SCI_GETLINEINDENTPOSITION, line) - send(SCI_POSITIONFROMLINE, line);
        }
        if (upper <= UE_MAX_PAYLOAD_BYTES)
            deferCapture(1, size_t(upper), [this, key] {
                typeKey(key.get());
                return UE_OK;
            });
        else
            deferInput([this, key] { return captureKey(key.get()); });
        event->accept();
    }
    void inputMethodEvent(QInputMethodEvent *event) override {
        // Постоянный ReadOnly отличается от временного ожидания Go/ACK.
        // Запрещённый commit не должен оставаться перед Copy в очереди навсегда.
        if(property("uniedit-user-readonly").toBool()){event->accept();return;}
        if (!event->commitString().isEmpty() || event->replacementLength()) {
            const auto text = event->commitString();
            const auto replacementStart = event->replacementStart();
            const auto replacementLength = event->replacementLength();
            if (!replacementStart && !replacementLength && text.isValidUtf16() && text.size() <= UE_MAX_PAYLOAD_BYTES / 6) {
                deferCapture(2, size_t(std::max<qsizetype>(1, text.size() * 6)), [this, text] {
                    replaceIME(text);
                    return UE_OK;
                });
                event->accept();
                return;
            }
            // IME commit имеет тот же порядок, что клавиши. Занятый State не
            // разрешает терять уже завершённую композицию ОС.
            deferInput([this, text, replacementStart, replacementLength] {
                if(property("uniedit-user-readonly").toBool())return true;
                if (!edits_->ready())
                    return false;
                const auto caret = send(SCI_GETCURRENTPOS);
                if (replacementStart || replacementLength) {
                    if (!selectionIntent())
                        return false;
                    const auto start = send(SCI_POSITIONRELATIVECODEUNITS, uptr_t(caret),
                                            replacementStart);
                    const auto end = send(SCI_POSITIONRELATIVECODEUNITS, uptr_t(start),
                                          replacementLength);
                    if (start < 0 || end < start)
                        return true;
                    send(SCI_SETSEL, uptr_t(start), end);
                }
                // Большой commit остаётся потоковым; обычная композиция
                // показывается немедленно и проходит bounded capture как клавиша.
                if (!text.isValidUtf16() || text.size() > UE_MAX_PAYLOAD_BYTES / 3)
                    return edits_->proposeText(text, 2);
                auto normalized = text;
                normalized.replace(QStringLiteral("\r\n"), QStringLiteral("\n"));
                normalized.replace(QChar('\r'), QChar('\n'));
                const auto mode = send(SCI_GETEOLMODE);
                if (mode != SC_EOL_LF)
                    normalized.replace(QStringLiteral("\n"), mode == SC_EOL_CRLF
                        ? QStringLiteral("\r\n") : QStringLiteral("\r"));
                const auto bytes = normalized.toUtf8();
                // Нормализация CRLF может увеличить commit сверх одного frame.
                if (bytes.size() > UE_MAX_PAYLOAD_BYTES)
                    return edits_->proposeText(text, 2);
                if (!edits_->beginCapture(2))
                    return false;
                const auto status = guarded([&]() -> ue_status {
                    const auto start = send(SCI_GETSELECTIONSTART);
                    send(SCI_SETTARGETRANGE, uptr_t(start), send(SCI_GETSELECTIONEND));
                    // Явная длина сохраняет U+0000 внутри IME commit.
                    send(SCI_REPLACETARGET, uptr_t(bytes.size()),
                         reinterpret_cast<sptr_t>(bytes.constData()));
                    send(SCI_SETEMPTYSELECTION, uptr_t(start + bytes.size()));
                    return UE_OK;
                });
                edits_->finishCapture(status);
                return true;
            });
        }
        // Preedit не вставляется в Scintilla/root; commit — одна Go-транзакция.
        event->accept();
    }
    void dragEnterEvent(QDragEnterEvent *event) override {
        if (edits_->ready() && event->mimeData()->hasText())
            event->acceptProposedAction();
        else
            event->ignore();
    }
    void dragMoveEvent(QDragMoveEvent *event) override {
        if (edits_->ready() && event->mimeData()->hasText())
            event->acceptProposedAction();
        else
            event->ignore();
    }
    void dropEvent(QDropEvent *event) override {
        if (!edits_->ready() || !event->mimeData()->hasText()) {
            event->ignore();
            return;
        }
        // ScintillaQt::StartDrag строит MIME выделения через fromUtf8, и недопустимые байты
        // проекции дошли бы до вставки как U+FFFD. Для такого диапазона вставляются
        // исходные байты проекции; проверка совпадает с utf8.Valid Go: суррогаты,
        // избыточная длина и неполные последовательности недопустимы, несимволы допустимы.
        QByteArray projection;
        if (event->source() == this) {
            const auto start = send(SCI_GETSELECTIONSTART), end = send(SCI_GETSELECTIONEND);
            const auto *bytes = reinterpret_cast<const char *>(
                send(SCI_GETRANGEPOINTER, uptr_t(start), end - start));
            if (!QUtf8StringView(bytes, end - start).isValidUtf8())
                projection = QByteArray(bytes, end - start);
        }
        const auto point = event->position().toPoint();
        const auto position = send(SCI_POSITIONFROMPOINTCLOSE, uptr_t(point.x()), point.y());
        if (position < 0) {
            event->ignore();
            return;
        }
        if (!selectionIntent()) {
            event->ignore();
            return;
        }
        send(SCI_SETEMPTYSELECTION, uptr_t(position));
        if (projection.isEmpty() ? edits_->proposeText(event->mimeData()->text(), 3)
                                 : edits_->proposeBytes(std::move(projection), 3))
            event->acceptProposedAction();
        else
            event->ignore();
    }
    void contextMenuEvent(QContextMenuEvent *event) override {
        // Меню приложения будет использовать те же команды Go, native Undo/Save
        // нет.
        event->accept();
    }
    void closeEvent(QCloseEvent *event) override {
        emitAction(UE_ACTION_CLOSE);
        event->ignore();
    }
    /** Мышь меняет источник selection intent, даже если offsets совпали с clamp. */
    void mousePressEvent(QMouseEvent *event) override {
        if (!selectionIntent()) {
            event->ignore();
            return;
        }
        ScintillaEditBase::mousePressEvent(event);
    }
    /** Drag выделения инвалидирует прежний логический Ctrl+A только при кнопке. */
    void mouseMoveEvent(QMouseEvent *event) override {
        if (event->buttons() != Qt::NoButton && !selectionIntent()) {
            event->ignore();
            return;
        }
        ScintillaEditBase::mouseMoveEvent(event);
    }
    /** Двойной щелчок тоже является самостоятельным выбором native диапазона. */
    void mouseDoubleClickEvent(QMouseEvent *event) override {
        if (!selectionIntent()) {
            event->ignore();
            return;
        }
        ScintillaEditBase::mouseDoubleClickEvent(event);
    }

  private:
    /** replaceIME вставляет завершённую композицию с EOL документа и явной
     * длиной (U+0000 сохраняется). Caller уже открыл bounded capture. */
    void replaceIME(QString text) {
        text.replace(QStringLiteral("\r\n"), QStringLiteral("\n"));
        text.replace(QChar('\r'), QChar('\n'));
        const auto mode = send(SCI_GETEOLMODE);
        if (mode != SC_EOL_LF)
            text.replace(QStringLiteral("\n"), mode == SC_EOL_CRLF
                ? QStringLiteral("\r\n") : QStringLiteral("\r"));
        const auto bytes = text.toUtf8();
        const auto start = send(SCI_GETSELECTIONSTART);
        send(SCI_SETTARGETRANGE, uptr_t(start), send(SCI_GETSELECTIONEND));
        send(SCI_REPLACETARGET, uptr_t(bytes.size()), reinterpret_cast<sptr_t>(bytes.constData()));
        send(SCI_SETEMPTYSELECTION, uptr_t(start + bytes.size()));
    }
    void highlightBraces() {
        auto position = send(SCI_GETCURRENTPOS);
        const auto brace = [this](sptr_t at) {
            const auto ch = send(SCI_GETCHARAT, at);
            return ch == '(' || ch == ')' || ch == '[' || ch == ']' || ch == '{' || ch == '}';
        };
        if (position > 0 && brace(position - 1)) --position;
        else if (!brace(position)) position = -1;
        if (!property("uniedit-match-braces").toBool() || position < 0) {
            send(SCI_BRACEHIGHLIGHT, uptr_t(-1), -1);
            return;
        }
        const auto match = send(SCI_BRACEMATCH, position, 0);
        if (match < 0 && document_->mode == UE_FULL) send(SCI_BRACEBADLIGHT, position);
        else if (match < 0) send(SCI_BRACEHIGHLIGHT, uptr_t(-1), -1);
        else send(SCI_BRACEHIGHLIGHT, position, match);
    }
    void typeKey(QKeyEvent *event) {
        ScintillaEditBase::keyPressEvent(event);
        if (!property("uniedit-auto-indent").toBool() ||
            (event->key() != Qt::Key_Return && event->key() != Qt::Key_Enter)) return;
        const auto line = send(SCI_LINEFROMPOSITION, send(SCI_GETCURRENTPOS));
        if (line > 0) {
            send(SCI_SETLINEINDENTATION, line, send(SCI_GETLINEINDENTATION, line - 1));
            send(SCI_GOTOPOS, send(SCI_GETLINEINDENTPOSITION, line));
        }
    }
    /** captureKey применяет одно редактирующее нажатие; false — канал правок занят. */
    bool captureKey(QKeyEvent *event) {
        if(property("uniedit-user-readonly").toBool())return true;
        if (!edits_->beginCapture())
            return false;
        const auto status = guarded([&]() -> ue_status {
            typeKey(event);
            return UE_OK;
        });
        edits_->finishCapture(status);
        if (status != UE_OK) {
            document_->failedProjection = true;
            document_->inputEnabled = false;
        }
        return true;
    }
    /** deferInput сохраняет порядок ввода: пока очередь не пуста, новый ввод
     * встаёт за ней. Ввод применяется, когда Go разрешит его документу; документ
     * только для чтения разрешения не получает, и ввод к нему не применяется. */
    void deferInput(std::function<bool()> attempt) {
        pendingInput_.push_back({std::move(attempt), {}, 0, 0, false});
        drainInput();
    }
    /** deferCapture объединяет только уже накопленный соседний ввод одного
     * источника. Первая буква не ждёт debounce; одна правка остаётся in-flight. */
    void deferCapture(uint32_t origin, size_t upper, std::function<ue_status()> mutate) {
        if(property("uniedit-user-readonly").toBool())return;
        const bool canPreview = !actionPending_ && std::all_of(pendingInput_.begin(), pendingInput_.end(),
            [](const PendingInput &input) { return input.previewed; });
        pendingInput_.push_back({{}, std::move(mutate), origin, upper, false});
        if (canPreview && edits_->beginPreview(origin, upper)) {
            const auto status = guarded(pendingInput_.back().mutate);
            edits_->finishCapture(status);
            pendingInput_.back().previewed = true;
        }
        drainInput();
    }
    /** drainInput применяет отложенный ввод, пока канал правок свободен. */
    void drainInput() {
        while (!pendingInput_.empty() || afterTextCommand_) {
            if (afterTextCommand_) {
                if (!afterTextCommand_()) {
                    if (!inputRetry_.isActive()) inputRetry_.start();
                    return;
                }
                afterTextCommand_ = {};
                continue;
            }
            if(pendingInput_.front().mutate && !pendingInput_.front().previewed && property("uniedit-user-readonly").toBool()) {
                pendingInput_.pop_front();continue;
            }
            if (pendingInput_.front().previewed && edits_->flushPreview()) {
                do { pendingInput_.pop_front(); }
                while (!pendingInput_.empty() && pendingInput_.front().previewed);
                continue;
            }
            if (pendingInput_.front().previewed) {
                if (!inputRetry_.isActive()) inputRetry_.start();
                return;
            }
            if (pendingInput_.front().mutate && edits_->beginCapture(pendingInput_.front().origin)) {
                const auto origin = pendingInput_.front().origin;
                size_t bytes = 0;
                auto status = UE_OK;
                while (!pendingInput_.empty() && pendingInput_.front().mutate &&
                       pendingInput_.front().origin == origin &&
                       bytes + pendingInput_.front().upper <= UE_MAX_PAYLOAD_BYTES) {
                    bytes += pendingInput_.front().upper;
                    status = guarded(pendingInput_.front().mutate);
                    pendingInput_.pop_front();
                    if (status != UE_OK)
                        break;
                }
                edits_->finishCapture(status);
                continue;
            }
            if (pendingInput_.front().mutate || !pendingInput_.front().attempt()) {
                if (!inputRetry_.isActive())
                    inputRetry_.start();
                return;
            }
            pendingInput_.pop_front();
        }
        inputRetry_.stop();
    }
    /** selectionIntent не позволяет трактовать пользовательский выбор как clamp Go. */
    bool selectionIntent() {
        if (document_->pendingSeq || document_->loading ||
            document_->selectionSerial == std::numeric_limits<uint64_t>::max())
            return false;
        ++document_->selectionSerial;
        setProperty("uniedit-selection-serial",
                    QVariant::fromValue<qulonglong>(document_->selectionSerial));
        return true;
    }
    /** emitNavigation передаёт клавишу/Shift/Ctrl владельцу всего root. */
    void emitNavigation(uint64_t options) noexcept {
        const auto result = guarded([&]() -> ue_status {
            return sendEditorAction(
                *document_, this,
                [this, options](ue_event event) {
                    event.arg1 = options;
                    return sink_(event);
                },
                UE_ACTION_NAVIGATE);
        });
        if (result != UE_OK)
            QApplication::beep();
    }
    ue_status emitAction(uint64_t action) noexcept {
        const auto result = guarded(
            [&]() -> ue_status { return sendEditorAction(*document_, this, sink_, action); });
        // При исчерпании кредита действие не выполняется локально.
        if (result != UE_OK && result != UE_BUSY)
            QApplication::beep();
        return result;
    }
    NativeDocument *document_;
    std::function<bool()> afterTextCommand_;
    NativeEventSink sink_;
    std::unique_ptr<EditEvents> edits_;
    /** PendingInput содержит либо действие/streaming proposal, либо bounded
     * native мутацию с верхней оценкой её UTF-8 payload для общего capture. */
    struct PendingInput {
        std::function<bool()> attempt;
        std::function<ue_status()> mutate;
        uint32_t origin;
        size_t upper;
        bool previewed;
    };
    std::deque<PendingInput> pendingInput_;
    /** actionPending_ удерживает ввод между доставкой действия и ответом Go. */
    bool actionPending_ = false;
    QTimer inputRetry_;
};
} // namespace

bool queueEditorAction(ScintillaEditBase *editor, std::function<ue_status()> send, bool barrier) {
    if (auto *owned = dynamic_cast<Editor *>(editor)) {
        owned->queueAction(std::move(send), barrier);
        return true;
    }
    return false;
}
bool queueEditorTextCommand(ScintillaEditBase *editor, unsigned message) {
    if (auto *owned = dynamic_cast<Editor *>(editor)) {
        owned->textCommand(message);
        return true;
    }
    return false;
}

NativeController::NativeController(NativeEventChannel channel)
    : thread_(QThread::currentThread()), channel_(std::move(channel)),
      clipboard_(std::make_unique<ClipboardTransfer>()) {
    channel_.editAvailable = [this] { return !editBusy_; };
    channel_.tryAcquireEdit = [this] {
        if (editBusy_)
            return false;
        editBusy_ = true;
        return true;
    };
    channel_.releaseEdit = [this] { editBusy_ = false; };
}
NativeController::~NativeController() {
    for (auto &entry : views_)
        delete entry.second->editor.data();
    for (auto &entry : browse_)
        delete entry.second->widget.data();
}
bool NativeController::empty() const { return views_.empty() && browse_.empty(); }
ue_status NativeController::attachShell(MainWindow *shell) {
    shell_ = shell;
    for (const auto &entry : views_) {
        const auto status = syncShell(entry.first);
        if (status != UE_OK)
            return status;
    }
    for (const auto &entry : browse_) {
        const auto status = syncShell(entry.first);
        if (status != UE_OK)
            return status;
    }
    return UE_OK;
}
void NativeController::activateTab(ue_handle handle) {
    if (shell_)
        shell_->activateView(handle);
}
ue_status NativeController::syncShell(ue_handle handle) {
    if (!shell_ || !handle)
        return UE_OK;
    const auto edit = views_.find(handle);
    if (edit != views_.end() && edit->second->editor) {
        const auto &doc = *edit->second;
        if (doc.replacing || doc.hidden)
            return UE_OK;
        const auto status = shell_->addView(handle, doc.documentID, doc.projectedRevision,
                                            doc.windowGeneration, doc.editor);
        if (status != UE_OK)
            return status;
        shell_->bindView(handle, doc.projectedRevision, doc.windowGeneration);
        return UE_OK;
    }
    const auto browse = browse_.find(handle);
    if (browse != browse_.end() && browse->second->widget) {
        const auto &doc = *browse->second;
        if (doc.replacing || doc.hidden) return UE_OK;
        const auto status = shell_->addView(handle, doc.documentID, doc.binding.revision,
                                            doc.binding.generation, doc.widget);
        if (status != UE_OK)
            return status;
        shell_->bindView(handle, doc.binding.revision, doc.binding.generation);
        return UE_OK;
    }
    shell_->removeView(handle);
    return UE_OK;
}
ue_status NativeController::updateTab(const ue_request &request, const QByteArray &payload) {
    if (!shell_)
        return UE_BUSY;
    if (payload.size() < 32)
        return UE_INVALID;
    const auto mode = static_cast<unsigned char>(payload[5]);
    const auto edit = views_.find(request.view_handle);
    if (edit != views_.end()) {
        const auto &doc = *edit->second;
        if (mode != (doc.mode == UE_FULL ? 2 : 3))
            return UE_INVALID;
        if (request.document_id != doc.documentID)
            return UE_STALE_HANDLE;
        if (doc.loading || request.expected_revision != doc.projectedRevision ||
            request.window_generation != doc.windowGeneration)
            return UE_STALE_REVISION;
    } else {
        const auto browse = browse_.find(request.view_handle);
        if (browse == browse_.end())
            return UE_STALE_HANDLE;
        const auto &doc = *browse->second;
        if (mode != 1)
            return UE_INVALID;
        if (request.document_id != doc.documentID)
            return UE_STALE_HANDLE;
        if (doc.loading || request.expected_revision != doc.binding.revision ||
            request.window_generation != doc.binding.generation)
            return UE_STALE_REVISION;
    }
    if (request.arg1)
        return UE_INVALID;
    const auto status = shell_->applyState(request.view_handle, request.arg0, payload);
    if (status == UE_OK && edit != views_.end()) {
        // До первого SetTabState новый hidden Editor может получить уже queued
        // событие ОС. Смена постоянного режима будит очередь и отбрасывает ввод,
        // сохраняя действия просмотра и временно задержанный ввод editable вкладки.
        auto *editor=edit->second->editor.data();
        const bool readOnly=(uint8_t(payload[2])&2)!=0;
        const bool changed=editor->property("uniedit-user-readonly").toBool()!=readOnly;
        editor->setProperty("uniedit-user-readonly",readOnly);
        if(changed)static_cast<Editor *>(editor)->resumeInput(false);
        // Меняется только правило нового ввода; существующие mixed EOL не трогаются.
        const auto ending = static_cast<unsigned char>(payload[4]);
        edit->second->editor->send(SCI_SETEOLMODE, ending == 1   ? SC_EOL_LF
                                                   : ending == 2 ? SC_EOL_CRLF
                                                                 : SC_EOL_CR);
    }
    return status;
}

ue_status NativeController::create(const ue_request &request, ue_event &reply) {
    if (request.view_handle || !request.document_id || !request.expected_revision ||
        !request.window_generation || !request.arg0 || !modeValid(request.flags) ||
        request.payload_handle)
        return UE_INVALID;
    if (request.arg1) {
        const auto edit = views_.find(request.arg1);
        const auto browse = browse_.find(request.arg1);
        if (edit != views_.end()) {
            const auto &old = *edit->second;
            if (old.documentID != request.document_id || old.references != 1 || old.loading ||
                old.pendingSeq || request.expected_revision < old.projectedRevision)
                return UE_BUSY;
        } else if (browse != browse_.end()) {
            const auto &old = *browse->second;
            if (old.documentID != request.document_id || old.references != 1 || old.loading ||
                request.expected_revision < old.binding.revision)
                return UE_BUSY;
        } else
            return UE_STALE_HANDLE;
    }
    auto document = std::make_unique<NativeDocument>();
    document->handle = newHandle();
    if (!document->handle)
        return UE_RESOURCE;
    document->documentID = request.document_id;
    document->projectedRevision = request.expected_revision;
    document->windowGeneration = request.window_generation;
    document->mode = ue_projection(request.flags);
    document->replacing = request.arg1;
    document->windowMap = {request.arg0, request.expected_revision, request.window_generation, 0};
    // Сначала резервируем registry, затем создаём widget: при bad_alloc нет
    // orphan.
    const auto handle = document->handle;
    views_.emplace(handle, std::move(document));
    try {
        views_.at(handle)->editor = new Editor(views_.at(handle).get(), channel_);
    } catch (...) {
        views_.erase(handle);
        throw;
    }
    reply.view_handle = handle;
    return UE_OK;
}

ue_status NativeController::execute(const ue_request &request, const QByteArray &payload,
                                    ue_event &reply) {
    if (QThread::currentThread() != thread_)
        return UE_WRONG_THREAD;
    if (request.kind == UE_CMD_CLIPBOARD_ABORT)
        return clipboard_->execute(request, payload);
    if (request.kind == UE_CMD_FILTER_SWAP || request.kind == UE_CMD_FILTER_RESTORE)
        return filterSwap(request);
    if (request.kind == UE_CMD_SET_TAB_STATE)
        return updateTab(request, payload);
    if (request.kind == UE_CMD_NAVIGATION_STATE || request.kind == UE_CMD_BROWSE_STATE) {
        const auto status = syncShell(request.view_handle);
        if (status != UE_OK) return status;
        if (!shell_) return UE_BUSY;
        return request.kind == UE_CMD_BROWSE_STATE ? shell_->browseState(request, payload) : shell_->navigation(request, payload);
    }
    if (request.kind == UE_CMD_CREATE_EDITOR)
        return create(request, reply);
    if (request.kind == UE_CMD_CREATE_BROWSE)
        return createBrowse(request, reply);
    if (browse_.find(request.view_handle) != browse_.end())
        return executeBrowse(request, payload, reply);
    const auto found = views_.find(request.view_handle);
    if (found == views_.end() || !found->second->editor)
        return UE_STALE_HANDLE;
    auto &document = *found->second;
    auto *editor = document.editor.data();
    if (request.document_id != document.documentID)
        return UE_STALE_HANDLE;
    if (request.kind == UE_CMD_SWAP_VIEW) {
        if (!document.replacing || request.arg0 != document.replacing || request.arg1 ||
            request.flags || !payload.isEmpty() || document.loading || document.failedProjection ||
            document.pendingSeq || request.expected_revision != document.projectedRevision ||
            request.window_generation != document.windowGeneration)
            return UE_STALE_REVISION;
        const auto oldEdit = views_.find(document.replacing);
        const auto oldBrowse = browse_.find(document.replacing);
        QWidget *oldWidget = nullptr;
        if (oldEdit != views_.end()) {
            if (oldEdit->second->references != 1 || oldEdit->second->pendingSeq ||
                oldEdit->second->documentID != document.documentID)
                return UE_BUSY;
            oldWidget = oldEdit->second->editor;
        } else if (oldBrowse != browse_.end()) {
            if (oldBrowse->second->references != 1 ||
                oldBrowse->second->documentID != document.documentID)
                return UE_BUSY;
            oldWidget = oldBrowse->second->widget;
        } else
            return UE_STALE_HANDLE;
        if (shell_) {
            const auto status =
                shell_->replaceView(document.replacing, document.handle, document.documentID,
                                    document.projectedRevision, document.windowGeneration, editor);
            if (status != UE_OK)
                return status;
        }
        delete oldWidget;
        if (oldEdit != views_.end())
            views_.erase(oldEdit);
        if (oldBrowse != browse_.end())
            browse_.erase(oldBrowse);
        document.replacing = 0;
        return UE_OK;
    }
    if (request.kind == UE_CMD_ACCEPT_EDIT) {
        if (!document.pendingSeq || request.arg0 != document.pendingSeq || !request.arg1 ||
            document.loading || document.failedProjection || !document.provisionalEdit)
            return UE_STALE_REVISION;
        if (document.projectedRevision == std::numeric_limits<uint64_t>::max() ||
            request.expected_revision != document.projectedRevision + 1 ||
            request.window_generation <= document.windowGeneration || payload.size() != 8)
            return UE_STALE_REVISION;
        const auto length = qFromLittleEndian<quint64>(payload.constData());
        if (length != static_cast<Editor *>(editor)->expectedLength())
            return UE_INVALID;
        static_cast<Editor *>(editor)->resolveProposal(true);
        document.windowMap = {request.arg1, request.expected_revision, request.window_generation,
                              length};
        document.projectedRevision = request.expected_revision;
        document.windowGeneration = request.window_generation;
        document.pendingSeq = 0;
        document.provisionalEdit = false;
        // ACK не меняет политику ширины колонки. В Full учитывается резерв
        // команд; Windowed сохраняет ширину подписей исходных строк.
        if (document.mode == UE_FULL)
            lineNumberMargin(editor, document.mode);
        reply.arg0 = document.lastNativeSeq;
        reply.arg1 = length;
        return UE_OK;
    }
    if (request.kind == UE_CMD_BEGIN_PROJECTION) {
        if (!modeValid(request.flags) || !request.arg0 || !nativeRange(request.arg1) ||
            request.expected_revision < document.projectedRevision ||
            request.window_generation <= document.windowGeneration)
            return UE_STALE_REVISION;
        if (request.expected_revision == document.projectedRevision &&
            request.arg0 != document.windowMap.root)
            return UE_STALE_REVISION;
        if (document.pendingSeq)
            return UE_BUSY;
        // Невидимая Scintilla держит следующую Document. Старый текст и его
        // scroll/selection остаются нетронутыми, включая отменённый draft.
        auto draft = std::make_unique<ScintillaEditBase>(editor);
        draft->hide();
        draft->send(SCI_SETUNDOCOLLECTION, false);
        draft->send(SCI_SETCODEPAGE, SC_CP_UTF8);
        draft->send(SCI_SETREADONLY, false);
        delete document.draftEditor.data();
        document.draftEditor = draft.release();
        document.loading = true;
        document.failedProjection = false;
        document.inputEnabled = false;
        document.provisionalEdit = false;
        document.staged = {request.arg0, request.expected_revision, request.window_generation,
                           request.arg1};
        document.stagedMode = ue_projection(request.flags);
        document.loaded = 0;
        return UE_OK;
    }
    const auto &binding = document.loading ? document.staged : document.windowMap;
    if (request.expected_revision != binding.revision ||
        request.window_generation != binding.generation)
        return UE_STALE_REVISION;
    if(request.kind==UE_CMD_INPUT_ADMISSION){
        if(request.arg0>1||request.arg1||!payload.isEmpty())return UE_INVALID;
        if(document.loading||document.failedProjection||document.pendingSeq||document.provisionalEdit)return UE_BUSY;
        reply.arg0=document.inputEnabled?1:0;
        document.inputEnabled=request.arg0!=0;
        return UE_OK;
    }
    if (request.kind == UE_CMD_EDIT_DATA_DONE) {
        if (!payload.isEmpty())
            return UE_INVALID;
        return static_cast<Editor *>(editor)->dataDone(request.arg0, request.arg1);
    }
    if (request.kind == UE_CMD_APPEND_PROJECTION) {
        if (!document.loading || document.failedProjection || !document.draftEditor ||
            request.arg0 != document.loaded ||
            uint64_t(payload.size()) > document.staged.length - document.loaded)
            return UE_INVALID;
        // Порция — байты проекции без проверки UTF-8: Go выдаёт недопустимые единицы как
        // есть, а Scintilla с SC_CP_UTF8 показывает их блоками xHH и шагает по ним побайтно.
        auto *draft = document.draftEditor.data();
        const auto result = guarded([&]() -> ue_status {
            draft->sends(SCI_ADDTEXT, uptr_t(payload.size()), payload.constData());
            return UE_OK;
        });
        if (result != UE_OK ||
            uint64_t(draft->send(SCI_GETLENGTH)) != document.loaded + uint64_t(payload.size())) {
            document.failedProjection = true;
            return result == UE_OK ? UE_RESOURCE : result;
        }
        document.loaded += uint64_t(payload.size());
        return UE_OK;
    }
    if (request.kind == UE_CMD_FINISH_PROJECTION ||
        request.kind == UE_CMD_FINISH_PROJECTION_STATE) {
        // Незавершённая последовательность в конце проекции — тоже недопустимые байты,
        // поэтому готовность определяется только полной длиной.
        if (!document.loading || document.failedProjection || !document.draftEditor ||
            document.loaded != document.staged.length)
            return UE_INVALID;
        uint64_t anchor = 0, caret = 0, viewport = 0, xOffset = 0;
        if (request.kind == UE_CMD_FINISH_PROJECTION_STATE) {
            if (payload.size() != 32 || request.arg0 > 1)
                return UE_INVALID;
            anchor = qFromLittleEndian<quint64>(payload.constData());
            caret = qFromLittleEndian<quint64>(payload.constData() + 8);
            viewport = qFromLittleEndian<quint64>(payload.constData() + 16);
            xOffset = qFromLittleEndian<quint64>(payload.constData() + 24);
            if (anchor > binding.length || caret > binding.length || viewport > binding.length ||
                xOffset > uint64_t(std::numeric_limits<int>::max()))
                return UE_INVALID;
        }
        auto *draft = document.draftEditor.data();
        for (const auto position : {anchor, caret, viewport}) {
            if (position < binding.length &&
                uint64_t(draft->send(SCI_POSITIONBEFORE, position + 1)) != position)
                return UE_INVALID;
        }
        // Pointer, binding и видимые координаты публикуются одним GUI callback.
        // После этого QObject draft освобождает лишь свою reference новой Document.
        document.programmatic = true;
        editor->send(SCI_SETDOCPOINTER, 0, draft->send(SCI_GETDOCPOINTER));
        configureEditorEndings(editor);
        editor->send(SCI_SETREADONLY, true);
        document.windowMap = document.staged;
        document.mode = document.stagedMode;
        editor->setProperty("uniedit-projection",int(document.mode));
        document.projectedRevision = binding.revision;
        document.windowGeneration = binding.generation;
        document.loading = false;
        document.inputEnabled = request.kind == UE_CMD_FINISH_PROJECTION_STATE && request.arg0 == 1;
        document.inputPermitted = document.inputEnabled;
        static_cast<Editor *>(editor)->resumeInput(document.inputEnabled);
        editor->send(SCI_EMPTYUNDOBUFFER);
        lineNumberMargin(editor, document.mode);
        editor->send(SCI_SETSEL, anchor, caret);
        scrollEditorViewport(editor, viewport, xOffset);
        document.programmatic = false;
        delete document.draftEditor.data();
        if (editor->hasFocus())
            QGuiApplication::inputMethod()->update(Qt::ImEnabled | Qt::ImReadOnly);
        reply.arg0 = document.lastNativeSeq;
        return UE_OK;
    }
    if (request.kind == UE_CMD_RETAIN_VIEW) {
        if (document.references == std::numeric_limits<uint64_t>::max())
            return UE_RESOURCE;
        ++document.references;
        reply.arg0 = document.references;
        return UE_OK;
    }
    if (request.kind == UE_CMD_RELEASE_VIEW || request.kind == UE_CMD_DISPOSE_VIEW) {
        if (request.kind == UE_CMD_DISPOSE_VIEW && document.references != 1)
            return UE_BUSY;
        if (request.kind == UE_CMD_RELEASE_VIEW && document.references > 1) {
            reply.arg0 = --document.references;
            return UE_OK;
        }
        if (shell_)
            shell_->removeView(request.view_handle);
        delete editor;
        views_.erase(found);
        return UE_OK;
    }
    if (request.kind == UE_CMD_RESOLVE_EDIT) {
        if (!document.pendingSeq || request.arg0 != document.pendingSeq ||
            (request.arg1 != 1 && request.arg1 != 2))
            return UE_STALE_REVISION;
        static_cast<Editor *>(editor)->resolveProposal();
        document.pendingSeq = 0;
        document.provisionalEdit = false;
        document.failedProjection = true;
        return UE_OK;
    }
    if (document.loading || document.failedProjection || document.pendingSeq)
        return UE_BUSY;
    if (request.kind == UE_CMD_LINE_LABELS) {
        if (document.loading || document.mode != UE_WINDOWED || request.arg0 || request.arg1 || payload.size() % 16) return UE_INVALID;
        uint64_t previous = 0;
        for (qsizetype at = 0; at < payload.size(); at += 16) {
            const auto offset = qFromLittleEndian<quint64>(payload.constData() + at);
            const auto number = qFromLittleEndian<quint64>(payload.constData() + at + 8);
            if (offset > document.windowMap.length || !number || (at && offset <= previous)) return UE_INVALID;
            previous = offset;
        }
        editor->send(SCI_MARGINTEXTCLEARALL);
        editor->send(SCI_SETMARGINTYPEN, 0, SC_MARGIN_RTEXT);
        quint64 widest = 0;
        for (qsizetype at = 0; at < payload.size(); at += 16) {
            const auto offset = qFromLittleEndian<quint64>(payload.constData() + at);
            const auto number = qFromLittleEndian<quint64>(payload.constData() + at + 8);
            const auto line = editor->send(SCI_LINEFROMPOSITION, offset);
            const auto text = QByteArray::number(qulonglong(number));
            editor->sends(SCI_MARGINSETTEXT, line, text.constData());
            editor->send(SCI_MARGINSETSTYLE, line, STYLE_LINENUMBER);
            widest = std::max(widest, number);
        }
        sourceNumberMargin(editor, widest);
        return UE_OK;
    }
    if (request.kind == UE_CMD_STYLE_PALETTE) {
        StylePalette palette;
        const auto status = decodePalette(payload, palette);
        if (status != UE_OK) return status;
        editor->setProperty("uniedit-style-language", qulonglong(request.arg1));
        return applyEditorPalette(editor, palette);
    }
    if ((request.kind == UE_CMD_STYLE_ROLES || request.kind == UE_CMD_STYLE_FOLDS) &&
        request.arg1 != editor->property("uniedit-style-language").toULongLong())
        return UE_STALE_REVISION;
    if (request.kind == UE_CMD_STYLE_ROLES)
        return applyEditorRoles(editor, request.arg0, payload, binding.length);
    if (request.kind == UE_CMD_STYLE_FOLDS)
        return applyEditorFolds(editor, request.arg0, payload);
    if (request.kind >= UE_CMD_CLIPBOARD_BEGIN && request.kind <= UE_CMD_CLIPBOARD_COMMIT)
        return clipboard_->execute(request, payload);
    if(request.kind==UE_CMD_ZOOM) {
        if(request.arg0>200 || request.arg1 || !payload.isEmpty())return UE_INVALID;
        const int zoom=int(request.arg0)-100;
        editor->setProperty("uniedit-zoom",zoom);
        editor->send(SCI_SETZOOM,zoom);
        if (document.mode == UE_FULL)
            lineNumberMargin(editor, UE_FULL);
        else
            sourceNumberMargin(editor, editor->property("uniedit-source-number-max").toULongLong());
        return UE_OK;
    }
    if (request.kind == UE_CMD_CAPTURE_VIEW) {
        reply.arg0 = document.selectionSerial;
        reply.arg1 = editor->send(SCI_GETWRAPMODE) != SC_WRAP_NONE;
        return captureEditorState(editor, reply.payload_handle);
    }
    if (request.kind == UE_CMD_NAVIGATE_LOCAL) {
        const auto key = int(request.arg0);
        if (request.arg1 & ~uint64_t(3) ||
            !(key == Qt::Key_Left || key == Qt::Key_Right || key == Qt::Key_Up ||
              key == Qt::Key_Down || key == Qt::Key_Home || key == Qt::Key_End ||
              key == Qt::Key_PageUp || key == Qt::Key_PageDown))
            return UE_INVALID;
        Qt::KeyboardModifiers modifiers;
        if (request.arg1 & 1)
            modifiers |= Qt::ShiftModifier;
        if (request.arg1 & 2)
            modifiers |= Qt::ControlModifier;
        static_cast<Editor *>(editor)->navigateLocal(key, modifiers);
        reply.arg0 = document.selectionSerial;
        reply.arg1 = editor->send(SCI_GETWRAPMODE) != SC_WRAP_NONE;
        return captureEditorState(editor, reply.payload_handle);
    }
    if (request.kind == UE_CMD_SCROLL_VIEW) {
        if (request.arg0 > binding.length || !nativeRange(request.arg0) ||
            request.arg1 > uint64_t(std::numeric_limits<int>::max()))
            return UE_INVALID;
        scrollEditorViewport(editor, request.arg0, request.arg1);
        return UE_OK;
    }
    if (request.kind == UE_CMD_PASTE)
        return static_cast<Editor *>(editor)->paste() ? UE_OK : UE_BUSY;
    if (request.kind == UE_CMD_SET_INPUT) {
        if (request.arg0 > 1)
            return UE_INVALID;
        const bool permissionChanged = document.inputPermitted != (request.arg0 == 1);
        document.inputEnabled = request.arg0 == 1;
        document.inputPermitted = document.inputEnabled;
        // Windows input context кэширует ImEnabled; разрешение после загрузки
        // должно обновляться без искусственного focus-out/focus-in.
        if (permissionChanged && editor->hasFocus())
            QGuiApplication::inputMethod()->update(Qt::ImEnabled | Qt::ImReadOnly);
        static_cast<Editor *>(editor)->resumeInput();
        return UE_OK;
    }
    if (request.kind == UE_CMD_SET_SELECTION) {
        if ((request.flags & ~uint32_t(UE_SELECTION_REVEAL)) || request.arg0 > binding.length || request.arg1 > binding.length ||
            !nativeRange(request.arg0) || !nativeRange(request.arg1))
            return UE_INVALID;
        // Позиции предварительно получены Go через WindowMap этой же generation.
        if (uint64_t(
                editor->send(SCI_POSITIONBEFORE, request.arg0 + (request.arg0 < binding.length))) !=
                request.arg0 &&
            request.arg0 < binding.length)
            return UE_INVALID;
        if (uint64_t(
                editor->send(SCI_POSITIONBEFORE, request.arg1 + (request.arg1 < binding.length))) !=
                request.arg1 &&
            request.arg1 < binding.length)
            return UE_INVALID;
        if (request.flags & UE_SELECTION_REVEAL) {
            const auto first = editor->send(SCI_LINEFROMPOSITION,std::min(request.arg0,request.arg1));
            const auto last = editor->send(SCI_LINEFROMPOSITION,std::max(request.arg0,request.arg1));
            editor->send(SCI_ENSUREVISIBLE,first);
            editor->send(SCI_ENSUREVISIBLE,last);
            editor->send(SCI_SHOWLINES,uptr_t(first),last);
        }
        editor->send(SCI_SETSEL, uptr_t(request.arg0), sptr_t(request.arg1));
        return UE_OK;
    }
    if (request.kind == UE_CMD_SHOW_VIEW) {
        if (document.replacing)
            return UE_BUSY;
        editor->show();
        return UE_OK;
    }
    return UE_INVALID;
}
ue_status NativeController::createBrowse(const ue_request &request, ue_event &reply) {
    if (request.view_handle || !request.document_id || !request.expected_revision ||
        !request.window_generation || !request.arg0 || request.flags || request.payload_handle)
        return UE_INVALID;
    if (request.arg1) {
        const auto edit = views_.find(request.arg1);
        const auto browse = browse_.find(request.arg1);
        if (edit == views_.end() && browse == browse_.end()) return UE_STALE_HANDLE;
        if (edit != views_.end() && (edit->second->documentID != request.document_id || edit->second->loading || edit->second->pendingSeq || edit->second->hidden)) return UE_BUSY;
        if (browse != browse_.end() && (browse->second->documentID != request.document_id || browse->second->loading || browse->second->hidden)) return UE_BUSY;
    }
    auto document = std::make_unique<BrowseDocument>();
    document->handle = newHandle();
    if (!document->handle)
        return UE_RESOURCE;
    document->documentID = request.document_id;
    document->binding = {request.arg0, request.expected_revision, request.window_generation, 0};
    document->replacing = request.arg1;
    const auto handle = document->handle;
    browse_.emplace(handle, std::move(document));
    try {
        auto *record = browse_.at(handle).get();
        record->widget =
            new BigFileView([record, sink = channel_.sendEvent](ue_event event) -> ue_status {
                event.view_handle = record->handle;
                event.document_id = record->documentID;
                event.revision = record->binding.revision;
                event.window_generation = record->binding.generation;
                if (record->loading)
                    return UE_BUSY;
                return sink(event);
            });
        record->widget->setObjectName(QStringLiteral("uniedit-browse-%1").arg(handle));
    } catch (...) {
        browse_.erase(handle);
        throw;
    }
    reply.view_handle = handle;
    return UE_OK;
}
ue_status NativeController::executeBrowse(const ue_request &request, const QByteArray &payload,
                                          ue_event &reply) {
    auto found = browse_.find(request.view_handle);
    if (found == browse_.end() || !found->second->widget)
        return UE_STALE_HANDLE;
    auto &document = *found->second;
    auto *widget = document.widget.data();
    if (document.documentID != request.document_id)
        return UE_STALE_HANDLE;
    if (request.kind == UE_CMD_BEGIN_PAGE) {
        if (!request.arg0 || request.arg1 > 4 * 1024 * 1024 ||
            request.window_generation <= document.binding.generation ||
            request.expected_revision < document.binding.revision ||
            (request.expected_revision == document.binding.revision &&
             request.arg0 != document.binding.root))
            return UE_STALE_REVISION;
        widget->beginPage();
        document.loading = true;
        document.staged = {request.arg0, request.expected_revision, request.window_generation,
                           request.arg1};
        return UE_OK;
    }
    const auto &binding = document.loading ? document.staged : document.binding;
    if (binding.revision != request.expected_revision ||
        binding.generation != request.window_generation)
        return UE_STALE_REVISION;
    if (request.kind == UE_CMD_APPEND_FRAGMENTS) {
        if (!document.loading || payload.isEmpty())
            return UE_INVALID;
        // Сначала проверяем framing всего пакета. Ни при каком отказе draft
        // не заменяет показанную страницу; Finish требует точной полной длины.
        qsizetype at = 0;
        while (at < payload.size()) {
            if (payload.size() - at < 4)
                return UE_INVALID;
            const auto size = qFromLittleEndian<quint32>(payload.constData() + at);
            at += 4;
            if (size < 25 || size > 65536 + 24 || size > uint64_t(payload.size() - at))
                return UE_INVALID;
            at += size;
        }
        at = 0;
        while (at < payload.size()) {
            const auto size = qFromLittleEndian<quint32>(payload.constData() + at);
            at += 4;
            const auto *bytes = payload.constData() + at;
            const auto line = qFromLittleEndian<quint64>(bytes),
                       offset = qFromLittleEndian<quint64>(bytes + 8),
                       flags = qFromLittleEndian<quint64>(bytes + 16);
            if (offset > binding.length || uint64_t(size - 24) > binding.length - offset)
                return UE_INVALID;
            const auto status = widget->appendFragment(
                line, offset, flags, QByteArray::fromRawData(bytes + 24, size - 24));
            if (status != UE_OK)
                return status;
            at += size;
        }
        return UE_OK;
    }
    if (request.kind == UE_CMD_APPEND_FRAGMENT) {
        if (!document.loading || payload.size() < 25 || payload.size() > 65536 + 24)
            return UE_INVALID;
        const auto *bytes = payload.constData();
        const auto line = qFromLittleEndian<quint64>(bytes),
                   offset = qFromLittleEndian<quint64>(bytes + 8),
                   flags = qFromLittleEndian<quint64>(bytes + 16);
        if (offset > binding.length || uint64_t(payload.size() - 24) > binding.length - offset)
            return UE_INVALID;
        // fromRawData заимствует только на время вызова; appendFragment
        // deep-copies.
        return widget->appendFragment(line, offset, flags,
                                      QByteArray::fromRawData(bytes + 24, payload.size() - 24));
    }
    if (request.kind == UE_CMD_FINISH_PAGE) {
        if (!document.loading || widget->stagedLength() != binding.length)
            return UE_INVALID;
        const auto status = widget->finishPage();
        if (status != UE_OK)
            return status;
        document.binding = document.staged;
        document.loading = false;
        return UE_OK;
    }
    if (request.kind == UE_CMD_RETAIN_VIEW) {
        if (document.references == std::numeric_limits<uint64_t>::max())
            return UE_RESOURCE;
        reply.arg0 = ++document.references;
        return UE_OK;
    }
    if (request.kind == UE_CMD_RELEASE_VIEW || request.kind == UE_CMD_DISPOSE_VIEW) {
        if (request.kind == UE_CMD_DISPOSE_VIEW && document.references != 1)
            return UE_BUSY;
        if (request.kind == UE_CMD_RELEASE_VIEW && document.references > 1) {
            reply.arg0 = --document.references;
            return UE_OK;
        }
        if (shell_)
            shell_->removeView(request.view_handle);
        delete widget;
        browse_.erase(found);
        return UE_OK;
    }
    if (document.loading)
        return UE_BUSY;
    if (request.kind >= UE_CMD_CLIPBOARD_BEGIN && request.kind <= UE_CMD_CLIPBOARD_COMMIT)
        return clipboard_->execute(request, payload);
    if (request.kind == UE_CMD_SCROLL_VIEW)
        return payload.isEmpty() ? widget->scroll(request.arg0, request.arg1) : UE_INVALID;
    if(request.kind==UE_CMD_ZOOM) {
        if(request.arg0>200 || request.arg1 || !payload.isEmpty())return UE_INVALID;
        const int zoom=int(request.arg0)-100;
        widget->setProperty("uniedit-zoom",zoom);
        if(auto *editor=widget->wrappedEditor())editor->send(SCI_SETZOOM,zoom);
        return UE_OK;
    }
    if (request.kind == UE_CMD_CAPTURE_VIEW)
        return widget->captureWrapped(reply);
    if (request.kind == UE_CMD_NAVIGATE_LOCAL) {
        const auto key = int(request.arg0);
        if (key < Qt::Key_Home || key > Qt::Key_PageDown) return UE_INVALID;
        return widget->navigateWrapped(uint32_t(key), request.arg1, reply);
    }
    if (request.kind == UE_CMD_SET_SELECTION)
        return request.flags & ~uint32_t(UE_SELECTION_REVEAL) ? UE_INVALID : widget->setSelection(request.arg0, request.arg1);
    if (request.kind == UE_CMD_STYLE_PALETTE) {
        StylePalette palette;
        const auto status = decodePalette(payload, palette);
        if (status != UE_OK) return status;
        widget->setProperty("uniedit-style-language", qulonglong(request.arg1));
        return widget->applyPalette(palette);
    }
    if (request.kind == UE_CMD_STYLE_ROLES &&
        request.arg1 != widget->property("uniedit-style-language").toULongLong())
        return UE_STALE_REVISION;
    if (request.kind == UE_CMD_STYLE_ROLES)
        return widget->applyRoles(request.arg0, payload);
    if (request.kind == UE_CMD_SHOW_VIEW) {
        widget->show();
        return UE_OK;
    }
    return UE_INVALID;
}

} // namespace uniedit
