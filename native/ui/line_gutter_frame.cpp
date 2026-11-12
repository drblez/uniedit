#include "ScintillaEditBase.h"
#include "big_file_view.h"
#include "line_command_gutter.h"
#include "main_window.h"
#include "scintilla_view.h"
#include <QScrollBar>
#include <QtEndian>
#include <algorithm>

namespace uniedit {
LineGutterFrame MainWindow::lineFrame() const {
  LineGutterFrame frame;
  const auto handle = active();
  const auto found = views_.find(handle);
  if (found == views_.end() || !found->second.widget)
    return frame;
  const auto &tab = found->second;
  auto *widget = tab.widget.data();
  frame.binding.view_handle = handle;
  frame.binding.document_id = tab.document;
  frame.binding.expected_revision = tab.revision;
  frame.binding.window_generation = tab.generation;
  // Колонка номеров вида в координатах родителя поля: строковые команды
  // набираются прямо поверх номера строки, как в префиксной области ISPF.
  const auto column = [this](QWidget *viewport, int width) {
    const auto origin = viewport->mapTo(gutter_->parentWidget(), QPoint(0, 0));
    return QRect(origin, QSize(width, viewport->height()));
  };
  auto *browse = dynamic_cast<BigFileView *>(widget);
  auto *editor = qobject_cast<ScintillaEditBase *>(widget);
  if (browse && browse->wrappedEditor()) editor = browse->wrappedEditor();
  if (editor) {
    const auto first = editor->send(SCI_GETFIRSTVISIBLELINE);
    frame.height = std::max(1, int(editor->send(SCI_TEXTHEIGHT, 0)));
    // Метки вида CC, DD или I10 должны помещаться: поле номеров не уже шести знаков.
    // Функция вызывается только при видимом поле строковых команд.
    if (!browse)
      setEditorNumberPrefixColumns(editor, 6);
    frame.column = column(editor->viewport(), int(editor->send(SCI_GETMARGINWIDTHN, 0)));
    frame.font = editor->font();
    const auto count = editor->viewport()->height() / frame.height + 1;
    const auto lines = editor->send(SCI_GETLINECOUNT);
    for (int row = 0; row < count; ++row) {
      const auto line = editor->send(SCI_DOCLINEFROMVISIBLE, first + row);
      if (line < 0 || line >= lines)
        break;
      // Продолжение soft wrap не является новой исходной строкой/командой.
      if (first + row != editor->send(SCI_VISIBLEFROMDOCLINE, line)) {
        frame.rows.push_back({0});
        continue;
      }
      uint64_t source = 0;
      if (browse)
        source = browse->sourceLineAt(uint64_t(editor->send(SCI_POSITIONFROMLINE, line)));
      else if (editor->property("uniedit-projection").toInt() == UE_FULL)
        source = uint64_t(line) + 1;
      else if (tab.sourceRowsGeneration == tab.generation &&
               tab.sourceRowsRevision == tab.revision) {
        const auto offset = uint64_t(editor->send(SCI_POSITIONFROMLINE, line));
        const auto item =
            std::lower_bound(tab.sourceRows.begin(), tab.sourceRows.end(),
                             offset, [](const auto &pair, uint64_t value) {
                               return pair.first < value;
                             });
        if (item != tab.sourceRows.end() && item->first == offset)
          source = item->second;
      }
      frame.rows.push_back({source});
    }
  } else if (browse) {
    frame.height = std::max(1, browse->fontMetrics().height());
    frame.column = column(browse->viewport(), browse->rulerInset());
    frame.font = browse->font();
    const auto first = size_t(browse->verticalScrollBar()->value());
    const auto count = browse->viewport()->height() / frame.height + 1;
    for (int row = 0;
         row < count && first + size_t(row) < browse->fragmentCount(); ++row)
      frame.rows.push_back({browse->originalLine(first + size_t(row))});
  }
  return frame;
}
ue_status MainWindow::lineCommands(const ue_request &request,
                                   const QByteArray &payload, ue_event &reply) {
  if (request.kind != UE_CMD_LINE_ROWS) {
    const auto status = gutter_->execute(request, payload, reply);
    if (status == UE_OK && (request.kind == UE_CMD_LINE_TOGGLE || request.kind == UE_CMD_LINE_CLEAR))
      refresh();
    return status;
  }
  if (request.arg0 > 1 || request.arg1 > 1 || payload.size() % 16)
    return UE_INVALID;
  const auto found = views_.find(request.view_handle);
  if (found == views_.end())
    return UE_STALE_HANDLE;
  auto &tab = found->second;
  if (tab.document != request.document_id ||
      tab.revision != request.expected_revision ||
      tab.generation != request.window_generation)
    return UE_STALE_REVISION;
  if (!request.arg0) {
    std::vector<std::pair<uint64_t, uint64_t>> empty;
    tab.sourceRows.swap(empty);
    tab.sourceRowsGeneration = tab.sourceRowsRevision = 0;
  }
  uint64_t last = tab.sourceRows.empty() ? 0 : tab.sourceRows.back().first;
  bool first = tab.sourceRows.empty();
  for (qsizetype offset = 0; offset < payload.size(); offset += 16) {
    const auto local = qFromLittleEndian<quint64>(payload.constData() + offset),
               source =
                   qFromLittleEndian<quint64>(payload.constData() + offset + 8);
    if (!source || (!first && local <= last))
      return UE_INVALID;
    last = local;
    first = false;
  }
  for (qsizetype offset = 0; offset < payload.size(); offset += 16)
    tab.sourceRows.emplace_back(
        qFromLittleEndian<quint64>(payload.constData() + offset),
        qFromLittleEndian<quint64>(payload.constData() + offset + 8));
  if (request.arg1) {
    tab.sourceRowsGeneration = tab.generation;
    tab.sourceRowsRevision = tab.revision;
    if (auto *editor = qobject_cast<ScintillaEditBase *>(tab.widget.data());
        editor &&
        editor->property("uniedit-projection").toInt() == UE_WINDOWED) {
      editor->send(SCI_MARGINTEXTCLEARALL);
      editor->send(SCI_SETMARGINTYPEN, 0, SC_MARGIN_RTEXT);
      quint64 widest = 0;
      for (const auto &row : tab.sourceRows) {
        const auto line = editor->send(SCI_LINEFROMPOSITION, row.first);
        const auto text = QByteArray::number(qulonglong(row.second));
        editor->sends(SCI_MARGINSETTEXT, line, text.constData());
        editor->send(SCI_MARGINSETSTYLE, line, STYLE_LINENUMBER);
        widest = std::max<quint64>(widest, row.second);
      }
      // Узкое поле по наибольшему номеру с последующим расширением, а не запас на 20 цифр.
      sourceNumberMargin(editor, widest);
    }
  }
  return UE_OK;
}
} // namespace uniedit
