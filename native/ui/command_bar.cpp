#include "command_bar.h"
#include "bridge_internal.h"
#include <QEvent>
#include <QHBoxLayout>
#include <QKeyEvent>
#include <QLabel>
#include <QStringDecoder>
#include <QTextCursor>
#include <QToolBar>
#include <algorithm>
#include <limits>

namespace uniedit {
CommandBar::CommandBar(QWidget *parent, NativeEventSink sink,
                       std::function<ue_request()> binding)
    : QWidget(parent), sink_(std::move(sink)), binding_(std::move(binding)) {
  setObjectName(QStringLiteral("command-bar"));
  auto *layout = new QHBoxLayout(this);
  layout->setContentsMargins(2, 0, 2, 0);
  layout->addWidget(new QLabel(QStringLiteral("Command ===>"), this));
  input_ = new QPlainTextEdit(this);
  input_->setObjectName(QStringLiteral("command-input"));
  input_->setLineWrapMode(QPlainTextEdit::NoWrap);
  input_->setMaximumBlockCount(0);
  input_->setFixedHeight(input_->fontMetrics().height() + 12);
  input_->setVerticalScrollBarPolicy(Qt::ScrollBarAlwaysOff);
  input_->setHorizontalScrollBarPolicy(Qt::ScrollBarAlwaysOff);
  input_->installEventFilter(this);
  layout->addWidget(input_, 1);
  message_ = new QLabel(this);
  message_->setObjectName(QStringLiteral("command-message"));
  message_->setTextFormat(Qt::PlainText);
  layout->addWidget(message_);
  retry_.setInterval(25);
  QObject::connect(&retry_, &QTimer::timeout, this, [this] { flush(); });
  retry_.start();
  // Поле растягивается на всю ширину панели, а не остаётся по sizeHint.
  setSizePolicy(QSizePolicy::Expanding, QSizePolicy::Fixed);
  // Внутри QToolBar видимостью управляет панель: QWidget::setVisible у виджета
  // панели не пересчитывает её раскладку, и поле оставалось обрезанным полосой
  // высотой в 21 точку и шириной в 46.
  if (!qobject_cast<QToolBar *>(parent))
    hide();
}
/** host возвращает панель, в которую вложено поле, либо nullptr. */
QToolBar *CommandBar::host() const { return qobject_cast<QToolBar *>(parentWidget()); }
void CommandBar::flush() {
  if (pending_ && sink_(staged_) == UE_OK)
    pending_ = false;
}
void CommandBar::submit() {
  if (token_ || input_->document()->isEmpty())
    return;
  const auto chars =
      uint64_t(std::max(0, input_->document()->characterCount() - 1));
  if (chars > std::numeric_limits<uint64_t>::max() / 4)
    return;
  token_ = newHandle();
  if (!token_)
    return;
  upper_ = chars * 4;
  blocks_ = uint64_t(input_->document()->blockCount());
  const auto binding = binding_();
  staged_ = {};
  staged_.kind = UE_EVENT_COMMAND;
  staged_.request_id = token_;
  staged_.view_handle = binding.view_handle;
  staged_.document_id = binding.document_id;
  staged_.revision = binding.expected_revision;
  staged_.window_generation = binding.window_generation;
  staged_.arg0 = upper_;
  staged_.arg1 = blocks_;
  input_->setReadOnly(true);
  message_->clear();
  pending_ = true;
  flush();
}
void CommandBar::recall(bool previous) {
  if (token_ || history_.isEmpty())
    return;
  if (previous) {
    if (historyIndex_ == history_.size())
      draft_ = input_->toPlainText();
    if (historyIndex_ > 0)
      --historyIndex_;
  } else {
    if (historyIndex_ >= history_.size())
      return;
    ++historyIndex_;
  }
  input_->setPlainText(
      historyIndex_ == history_.size() ? draft_ : history_[historyIndex_]);
  auto cursor = input_->textCursor();
  cursor.movePosition(QTextCursor::End);
  input_->setTextCursor(cursor);
}
void CommandBar::complete() {
  if (token_ || input_->document()->characterCount() > 17)
    return;
  const auto prefix = input_->toPlainText();
  const QStringList names = {
      QStringLiteral("FIND"),           QStringLiteral("CHANGE"),
      QStringLiteral("LOCATE"),         QStringLiteral("EXCLUDE"),
      QStringLiteral("RESET EXCLUDED"), QStringLiteral("COLS"),
      QStringLiteral("ONLY"),           QStringLiteral("CONTEXT")};
  QString match;
  for (const auto &name : names)
    if (name.startsWith(prefix, Qt::CaseInsensitive)) {
      if (!match.isEmpty())
        return;
      match = name;
    }
  if (match.isEmpty())
    return;
  input_->setPlainText(match + QChar(' '));
  auto cursor = input_->textCursor();
  cursor.movePosition(QTextCursor::End);
  input_->setTextCursor(cursor);
}
bool CommandBar::eventFilter(QObject *object, QEvent *event) {
  if (object != input_)
    return QWidget::eventFilter(object, event);
  if (event->type() == QEvent::ShortcutOverride) {
    auto *key = static_cast<QKeyEvent *>(event);
    if (key->matches(QKeySequence::Copy) || key->matches(QKeySequence::Cut) ||
        key->matches(QKeySequence::Paste) ||
        key->matches(QKeySequence::SelectAll) ||
        key->matches(QKeySequence::Undo) || key->matches(QKeySequence::Redo)) {
      event->accept();
      return true;
    }
  }
  if (event->type() == QEvent::KeyPress) {
    auto *key = static_cast<QKeyEvent *>(event);
    if (key->key() == Qt::Key_Return || key->key() == Qt::Key_Enter) {
      guarded([&]() -> ue_status {
        submit();
        return UE_OK;
      });
      return true;
    }
    if (key->key() == Qt::Key_Up) {
      guarded([&]() -> ue_status {
        recall(true);
        return UE_OK;
      });
      return true;
    }
    if (key->key() == Qt::Key_Down) {
      guarded([&]() -> ue_status {
        recall(false);
        return UE_OK;
      });
      return true;
    }
    if (key->key() == Qt::Key_Tab) {
      guarded([&]() -> ue_status {
        complete();
        return UE_OK;
      });
      return true;
    }
    if (!token_)
      historyIndex_ = history_.size();
  }
  return QWidget::eventFilter(object, event);
}
ue_status CommandBar::execute(const ue_request &request,
                              const QByteArray &payload, ue_event &reply) {
  if (request.kind == UE_CMD_COMMAND_TOGGLE) {
    if (request.arg0 > 2 || request.arg1 || !payload.isEmpty())
      return UE_INVALID;
    QWidget *shown = host() ? static_cast<QWidget *>(host()) : this;
    const bool show = request.arg0 == 0 ? shown->isHidden() : request.arg0 == 1;
    shown->setVisible(show);
    if (!shown->isHidden())
      input_->setFocus(Qt::ShortcutFocusReason);
    reply.arg0 = !shown->isHidden();
    return UE_OK;
  }
  if (request.kind == UE_CMD_COMMAND_CLEAR) {
    if (request.arg0 || request.arg1 || !payload.isEmpty())
      return UE_INVALID;
    input_->setUndoRedoEnabled(false);
    input_->clear();
    input_->setUndoRedoEnabled(true);
    input_->setReadOnly(false);
    message_->clear();
    frozen_ = QString();
    draft_ = QString();
    QStringList empty;
    history_.swap(empty);
    historyIndex_ = 0;
    token_ = upper_ = blocks_ = 0;
    pending_ = granted_ = false;
    staged_ = {};
    if (host())
      host()->hide();
    else
      hide();
    return UE_OK;
  }
  if (!token_ || request.arg0 != token_)
    return UE_STALE_HANDLE;
  if (request.kind == UE_CMD_COMMAND_GRANT) {
    if (!payload.isEmpty() || granted_ ||
        upper_ > std::numeric_limits<uint64_t>::max() / 2 ||
        blocks_ > (std::numeric_limits<uint64_t>::max() - upper_ * 2) / 256 ||
        request.arg1 < upper_ * 2 + blocks_ * 256)
      return UE_RESOURCE;
    frozen_ = input_->toPlainText();
    if (uint64_t(frozen_.size()) * 4 != upper_)
      return UE_STALE_REVISION;
    granted_ = true;
    return UE_OK;
  }
  if (request.kind == UE_CMD_COMMAND_READ) {
    if (!granted_ || !payload.isEmpty() ||
        request.arg1 > uint64_t(frozen_.size()))
      return UE_INVALID;
    const qsizetype start = qsizetype(request.arg1);
    qsizetype count = std::min(qsizetype(16384), frozen_.size() - start);
    if (count && start + count < frozen_.size() &&
        frozen_[start + count - 1].isHighSurrogate())
      --count;
    if (start > 0 && start < frozen_.size() && frozen_[start].isLowSurrogate())
      return UE_INVALID;
    const auto bytes = frozen_.mid(start, count).toUtf8();
    const auto status =
        ue_payload_create(reinterpret_cast<const uint8_t *>(bytes.constData()),
                          uint64_t(bytes.size()), &reply.payload_handle);
    if (status != UE_OK)
      return status;
    reply.arg0 = uint64_t(start + count);
    reply.arg1 = start + count == frozen_.size();
    return UE_OK;
  }
  if (request.kind == UE_CMD_COMMAND_RESOLVE) {
    if (request.arg1 > 2)
      return UE_INVALID;
    QStringDecoder decoder(QStringDecoder::Utf8);
    const QString message = decoder.decode(payload);
    if (decoder.hasError() || message.contains(QChar('\0')))
      return UE_INVALID;
    if (request.arg1 != 2 && granted_) {
      history_.append(frozen_);
      historyIndex_ = history_.size();
      draft_.clear();
    }
    if (request.arg1 == 0)
      input_->clear();
    message_->setText(message);
    frozen_ = QString();
    token_ = 0;
    upper_ = blocks_ = 0;
    pending_ = granted_ = false;
    input_->setReadOnly(false);
    return UE_OK;
  }
  return UE_INVALID;
}
} // namespace uniedit
