#ifndef UNIEDIT_LINE_COMMAND_GUTTER_H
#define UNIEDIT_LINE_COMMAND_GUTTER_H
#include "scintilla_view.h"
#include <QFont>
#include <QMap>
#include <QRect>
#include <QTableWidget>
#include <QTimer>
#include <QVBoxLayout>
#include <QWidget>
#include <vector>

namespace uniedit {
/** Один видимый исходный line ID; ноль означает ещё не доказанный номер. */
struct LineGutterRow {
  uint64_t line = 0;
};
/** Заимствованный снимок активного viewport, без текста документа и файлового
 * I/O. */
struct LineGutterFrame {
  ue_request binding{};
  std::vector<LineGutterRow> rows;
  /** column — колонка номеров активного вида в координатах родителя поля;
   * пустая без вида. height — высота строки, font — шрифт номеров вида. */
  QRect column;
  int height = 20;
  QFont font;
};
/** Префиксная область ISPF поверх колонки номеров строк: пока метки нет, в
 * ячейке виден номер строки, набранная метка его заменяет. Primary marks
 * session, отдельный admitted batch. */
class LineCommandGutter final : public QWidget {
public:
  /** Создаёт поле без чтения документа.
   * @param parent QObject владелец; @param sink Bounded очередь численных
   * событий.
   * @param frame Даёт текущие source IDs/binding/геометрию без I/O. */
  LineCommandGutter(QWidget *parent, NativeEventSink sink,
                    std::function<LineGutterFrame()> frame);
  /** Выполняет Toggle/Grant/Read/Resolve/Clear.
   * @param request Token/credit/cursor/outcome; @param payload Безопасный
   * статус.
   * @param reply Получает owned chunk/next/done.
   * @return UE_OK либо invalid/stale/busy/resource, edit delta не создаётся. */
  ue_status execute(const ue_request &request, const QByteArray &payload,
                    ue_event &reply);

protected:
  /** Enter подтверждает целый набор полей, не посылает символ в document. */
  bool eventFilter(QObject *object, QEvent *event) override;

private:
  /** table_ — ограниченный текущим viewport редактор primary marks. */
  QTableWidget *table_;
  /** layout_ растягивает таблицу на всю колонку номеров. */
  QVBoxLayout *layout_;

  /** Первичные marks принадлежат session input, не текстовому root/history. */
  struct Marks {
    uint64_t revision = 0;
    QMap<uint64_t, QString> fields;
  };
  QMap<uint64_t, Marks> documents_;
  NativeEventSink sink_;
  std::function<LineGutterFrame()> frame_;
  QTimer timer_;
  ue_request displayed_{};
  ue_event staged_{};
  QByteArray frozen_;
  uint64_t token_ = 0, upper_ = 0, count_ = 0, frozenDocument_ = 0;
  bool pending_ = false, granted_ = false, changing_ = false;
  /** refresh использует только текущий bounded viewport, не читает stores. */
  void refresh();
  /** submit/flush передают численные оценки до materialize batch. */
  void submit();
  void flush();
  /** remember сохраняет изменённое поле в primary session модели. */
  void remember(QTableWidgetItem *item);
};
} // namespace uniedit
#endif
