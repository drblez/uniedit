#include "line_command_gutter.h"
#include "bridge_internal.h"
#include <QApplication>
#include <QHeaderView>
#include <QKeyEvent>
#include <QLineEdit>
#include <QPainter>
#include <QScopedValueRollback>
#include <QStyle>
#include <QSignalBlocker>
#include <QStringDecoder>
#include <QStyledItemDelegate>
#include <limits>

namespace uniedit {
namespace {
/** Delegate фиксирует поле до общего Enter, не передаёт клавишу в документ. */
class LineFieldDelegate final : public QStyledItemDelegate {
  std::function<void()> enter_;

public:
  /** @param parent QObject владелец; @param enter Подтверждает полный набор. */
  LineFieldDelegate(QObject *parent, std::function<void()> enter)
      : QStyledItemDelegate(parent), enter_(std::move(enter)) {}
  /** @param parent Родитель editor; @param option Геометрия; @param index
   * Ячейка.
   * @return Editor Qt с обработкой Enter после commitData, без document edit.
   */
  QWidget *createEditor(QWidget *parent, const QStyleOptionViewItem &option,
                        const QModelIndex &index) const override {
    auto *editor = QStyledItemDelegate::createEditor(parent, option, index);
    if (auto *line = qobject_cast<QLineEdit *>(editor)) {
      line->setMaxLength(std::numeric_limits<int>::max());
      auto *self = const_cast<LineFieldDelegate *>(this);
      QObject::connect(line, &QLineEdit::returnPressed, self, [self, line] {
        emit self->commitData(line);
        emit self->closeEditor(line);
        QTimer::singleShot(0, self, self->enter_);
      });
    }
    return editor;
  }
  /** Пустая ячейка показывает номер исходной строки, как префиксная область
   * ISPF; набранная метка рисуется вместо номера. Модель хранит только метку.
   * @param painter Рисование; @param option Геометрия; @param index Ячейка. */
  void paint(QPainter *painter, const QStyleOptionViewItem &option,
             const QModelIndex &index) const override {
    const auto line = index.data(Qt::UserRole).toULongLong();
    if (!index.data(Qt::DisplayRole).toString().isEmpty() || !line) {
      QStyledItemDelegate::paint(painter, option, index);
      return;
    }
    QStyleOptionViewItem number = option;
    initStyleOption(&number, index);
    number.text = QString::number(qulonglong(line));
    number.displayAlignment = Qt::AlignRight | Qt::AlignVCenter;
    number.palette.setColor(QPalette::Text,
                            option.palette.color(QPalette::PlaceholderText));
    QApplication::style()->drawControl(QStyle::CE_ItemViewItem, &number,
                                       painter, option.widget);
  }
};
} // namespace
LineCommandGutter::LineCommandGutter(QWidget *parent, NativeEventSink sink,
                                     std::function<LineGutterFrame()> frame)
    : QWidget(parent), sink_(std::move(sink)), frame_(std::move(frame)) {
  setObjectName(QStringLiteral("line-command-gutter"));
  layout_ = new QVBoxLayout(this);
  layout_->setContentsMargins(0, 0, 0, 0);
  layout_->setSpacing(0);
  table_ = new QTableWidget(this);
  table_->setObjectName(QStringLiteral("line-command-fields"));
  table_->setColumnCount(1);
  table_->horizontalHeader()->hide();
  table_->verticalHeader()->hide();
  table_->verticalHeader()->setMinimumSectionSize(1);
  table_->setHorizontalScrollBarPolicy(Qt::ScrollBarAlwaysOff);
  table_->setVerticalScrollBarPolicy(Qt::ScrollBarAlwaysOff);
  table_->setFrameShape(QFrame::NoFrame);
  table_->horizontalHeader()->setSectionResizeMode(QHeaderView::Stretch);
  // Метка набирается сразу поверх номера: щелчок и любая клавиша начинают ввод.
  table_->setEditTriggers(QAbstractItemView::CurrentChanged |
                          QAbstractItemView::SelectedClicked |
                          QAbstractItemView::DoubleClicked |
                          QAbstractItemView::AnyKeyPressed);
  table_->setItemDelegate(new LineFieldDelegate(table_, [this] {
    guarded([&]() -> ue_status {
      submit();
      return UE_OK;
    });
  }));
  table_->installEventFilter(this);
  layout_->addWidget(table_);
  table_->setToolTip(
      QStringLiteral("Исходная строка: I/In, D/Dn, R/Rn, C/Cn, M/Mn, X/Xn; "
                     "блоки DD, CC, MM, RR, XX; место A/B. Enter выполняет весь набор."));
  QObject::connect(table_, &QTableWidget::itemChanged, this,
                   [this](QTableWidgetItem *item) {
                     guarded([&]() -> ue_status {
                       remember(item);
                       return UE_OK;
                     });
                   });
  timer_.setInterval(25);
  QObject::connect(&timer_, &QTimer::timeout, this, [this] {
    guarded([&]() -> ue_status {
      flush();
      refresh();
      return UE_OK;
    });
  });
  timer_.start();
  hide();
}
void LineCommandGutter::remember(QTableWidgetItem *item) {
  if (changing_ || token_ || !item || !displayed_.document_id)
    return;
  const auto line = item->data(Qt::UserRole).toULongLong();
  if (!line)
    return;
  auto &marks = documents_[displayed_.document_id];
  if (marks.revision != displayed_.expected_revision) {
    marks.fields.clear();
    marks.revision = displayed_.expected_revision;
  }
  if (item->text().trimmed().isEmpty())
    marks.fields.remove(uint64_t(line));
  else
    marks.fields[uint64_t(line)] = item->text();
  QSignalBlocker blocker(table_);
  for (int row = 0; row < table_->rowCount(); ++row) {
    auto *other = table_->item(row, 0);
    if (other && other != item &&
        other->data(Qt::UserRole).toULongLong() == line)
      other->setText(item->text());
  }
}
void LineCommandGutter::refresh() {
  if (isHidden() || token_)
    return;
  const auto frame = frame_();
  bool changed =
      frame.binding.document_id != displayed_.document_id ||
      frame.binding.expected_revision != displayed_.expected_revision ||
      frame.binding.window_generation != displayed_.window_generation ||
      int(frame.rows.size()) != table_->rowCount();
  if (!changed)
    for (int i = 0; i < table_->rowCount(); ++i)
      if (!table_->item(i, 0) ||
          table_->item(i, 0)->data(Qt::UserRole).toULongLong() !=
              frame.rows[size_t(i)].line) {
        changed = true;
        break;
      }
  // Поле лежит поверх колонки номеров активного вида и повторяет её шрифт.
  if (geometry() != frame.column)
    setGeometry(frame.column);
  raise();
  if (table_->font() != frame.font)
    table_->setFont(frame.font);
  if (!changed)
    return;
  // FocusOut фиксирует поле старой исходной строки до смены строк viewport.
  if (auto *focus = QApplication::focusWidget();
      focus && table_->isAncestorOf(focus))
    focus->clearFocus();
  QScopedValueRollback<bool> updateGuard(changing_, true);
  displayed_ = frame.binding;
  auto &marks = documents_[displayed_.document_id];
  if (marks.revision != displayed_.expected_revision) {
    marks.fields.clear();
    marks.revision = displayed_.expected_revision;
  }
  table_->setRowCount(int(frame.rows.size()));
  for (int row = 0; row < table_->rowCount(); ++row) {
    const auto line = frame.rows[size_t(row)].line;
    auto *item = new QTableWidgetItem(marks.fields.value(line));
    item->setData(Qt::UserRole, QVariant::fromValue<qulonglong>(line));
    item->setFlags(
        line ? (Qt::ItemIsSelectable | Qt::ItemIsEnabled | Qt::ItemIsEditable)
             : Qt::NoItemFlags);
    if (!line)
      item->setToolTip(
          QStringLiteral("Исходный номер пока неизвестен. Перейдите к "
                         "известной исходной строке."));
    table_->setItem(row, 0, item);
    table_->setRowHeight(row, std::max(1, frame.height));
  }
  changing_ = false;
}
void LineCommandGutter::submit() {
  if (token_)
    return;
  const auto frame = frame_();
  if (!frame.binding.document_id ||
      frame.binding.document_id != displayed_.document_id ||
      frame.binding.expected_revision != displayed_.expected_revision)
    return;
  const auto found = documents_.constFind(displayed_.document_id);
  if (found == documents_.cend() || found->fields.isEmpty())
    return;
  upper_ = 0;
  count_ = uint64_t(found->fields.size());
  for (auto it = found->fields.cbegin(); it != found->fields.cend(); ++it) {
    const auto units = uint64_t(it.value().size());
    if (units > (std::numeric_limits<uint64_t>::max() - 32) / 4 ||
        upper_ > std::numeric_limits<uint64_t>::max() - (units * 4 + 32))
      return;
    upper_ += units * 4 + 32;
  }
  token_ = newHandle();
  if (!token_)
    return;
  frozenDocument_ = displayed_.document_id;
  staged_ = {};
  staged_.kind = UE_EVENT_LINE_COMMAND;
  staged_.request_id = token_;
  staged_.view_handle = frame.binding.view_handle;
  staged_.document_id = frame.binding.document_id;
  staged_.revision = frame.binding.expected_revision;
  staged_.window_generation = frame.binding.window_generation;
  staged_.arg0 = upper_;
  staged_.arg1 = count_;
  pending_ = true;
  table_->setEnabled(false);
  flush();
}
void LineCommandGutter::flush() {
  if (pending_ && sink_(staged_) == UE_OK)
    pending_ = false;
}
bool LineCommandGutter::eventFilter(QObject *object, QEvent *event) {
  if (object == table_ && event->type() == QEvent::KeyPress) {
    auto *key = static_cast<QKeyEvent *>(event);
    if (key->key() == Qt::Key_Return || key->key() == Qt::Key_Enter) {
      guarded([&]() -> ue_status {
        submit();
        return UE_OK;
      });
      return true;
    }
  }
  return QWidget::eventFilter(object, event);
}
ue_status LineCommandGutter::execute(const ue_request &request,
                                     const QByteArray &payload,
                                     ue_event &reply) {
  if (request.kind == UE_CMD_LINE_TOGGLE) {
    if (request.arg0 > 2 || request.arg1 || !payload.isEmpty())
      return UE_INVALID;
    setVisible(request.arg0 == 0 ? isHidden() : request.arg0 == 1);
    refresh();
    reply.arg0 = !isHidden();
    return UE_OK;
  }
  if (request.kind == UE_CMD_LINE_CLEAR) {
    if (request.arg0 || request.arg1 || !payload.isEmpty())
      return UE_INVALID;
    documents_.clear();
    frozen_ = QByteArray();
    token_ = upper_ = count_ = frozenDocument_ = 0;
    pending_ = granted_ = false;
    staged_ = {};
    changing_ = true;
    table_->clearContents();
    table_->setRowCount(0);
    changing_ = false;
    table_->setEnabled(true);
    displayed_ = {};
    hide();
    return UE_OK;
  }
  if (!token_ || request.arg0 != token_)
    return UE_STALE_HANDLE;
  if (request.kind == UE_CMD_LINE_GRANT) {
    if (!payload.isEmpty() || granted_ ||
        upper_ > std::numeric_limits<uint64_t>::max() / 2 ||
        count_ > (std::numeric_limits<uint64_t>::max() - upper_ * 2) / 256 ||
        request.arg1 < upper_ * 2 + count_ * 256 ||
        upper_ > uint64_t(std::numeric_limits<qsizetype>::max()))
      return UE_RESOURCE;
    frozen_.reserve(qsizetype(upper_));
    const auto &marks = documents_[frozenDocument_];
    if (marks.revision != staged_.revision ||
        uint64_t(marks.fields.size()) != count_)
      return UE_STALE_REVISION;
    for (auto it = marks.fields.cbegin(); it != marks.fields.cend(); ++it) {
      frozen_.append(QByteArray::number(qulonglong(it.key())));
      frozen_.append('\t');
      frozen_.append(it.value().toUtf8());
      frozen_.append('\n');
    }
    if (uint64_t(frozen_.size()) > upper_)
      return UE_RESOURCE;
    granted_ = true;
    reply.arg0 = uint64_t(frozen_.size());
    return UE_OK;
  }
  if (request.kind == UE_CMD_LINE_READ) {
    if (!granted_ || !payload.isEmpty() ||
        request.arg1 > uint64_t(frozen_.size()))
      return UE_INVALID;
    const auto start = qsizetype(request.arg1),
               count = std::min(qsizetype(64 << 10), frozen_.size() - start);
    const auto status = ue_payload_create(
        reinterpret_cast<const uint8_t *>(frozen_.constData() + start),
        uint64_t(count), &reply.payload_handle);
    if (status != UE_OK)
      return status;
    reply.arg0 = uint64_t(start + count);
    reply.arg1 = start + count == frozen_.size();
    return UE_OK;
  }
  if (request.kind == UE_CMD_LINE_RESOLVE) {
    if (request.arg1 > 2)
      return UE_INVALID;
    QStringDecoder decoder(QStringDecoder::Utf8);
    const QString message = decoder.decode(payload);
    if (decoder.hasError() || message.contains(QChar('\0')))
      return UE_INVALID;
    if (request.arg1 == 0)
      documents_.remove(frozenDocument_);
    frozen_ = QByteArray();
    token_ = upper_ = count_ = frozenDocument_ = 0;
    pending_ = granted_ = false;
    table_->setEnabled(true);
    displayed_ = {};
    refresh();
    if (!message.isEmpty())
      table_->setToolTip(message);
    return UE_OK;
  }
  return UE_INVALID;
}
} // namespace uniedit
