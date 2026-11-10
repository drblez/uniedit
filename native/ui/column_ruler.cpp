#include "column_ruler.h"
#include <QFontMetrics>
#include <QPainter>
#include <algorithm>
#include <limits>
namespace uniedit {
ColumnRuler::ColumnRuler(QWidget *parent) : QWidget(parent) {
  setObjectName(QStringLiteral("column-ruler"));
  hide();
}
void ColumnRuler::presentation(const QFont &font, int inset, uint64_t scroll,
                               bool unknown) {
  setFont(font);
  inset_ = std::max(0, inset);
  scroll_ = scroll;
  unknown_ = unknown;
  setFixedHeight(QFontMetrics(font).height() + 4);
  update();
}
void ColumnRuler::paintEvent(QPaintEvent *) {
  QPainter p(this);
  p.fillRect(rect(), palette().alternateBase());
  p.setPen(palette().text().color());
  const QFontMetrics metrics(font());
  const int cell = std::max(1, metrics.horizontalAdvance(QChar(' ')));
  const auto base = scroll_ / uint64_t(cell);
  const uint64_t first =
      base == std::numeric_limits<uint64_t>::max() ? base : base + 1;
  const int shift = int(scroll_ % uint64_t(cell));
  if (unknown_)
    p.drawText(2, height() - 3, QStringLiteral("лок."));
  uint64_t column = first;
  for (int x = inset_ - shift; x < width(); x += cell, ++column) {
    const QChar mark = column % 10 == 0  ? QChar('0' + int((column / 10) % 10))
                       : column % 5 == 0 ? QChar('+')
                                         : QChar('-');
    p.drawText(x, height() - 3, QString(mark));
    if (column == std::numeric_limits<uint64_t>::max())
      break;
  }
}
} // namespace uniedit
