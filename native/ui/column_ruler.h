#ifndef UNIEDIT_COLUMN_RULER_H
#define UNIEDIT_COLUMN_RULER_H
#include <QFont>
#include <QWidget>
#include <cstdint>
namespace uniedit {
/** Display-only шкала monospace колонок без текста/root/истории. */
class ColumnRuler final : public QWidget {
public:
  /** @param parent QObject-владелец; шкала изначально скрыта. */
  explicit ColumnRuler(QWidget *parent);
  /** @param font Шрифт проекции; @param inset Pixel поле номеров строк.
   * @param scroll Горизонтальное смещение pixels; @param unknown Prefix колонки
   * неизвестен. Геометрия копируется; файлового I/O и изменения документа нет.
   */
  void presentation(const QFont &font, int inset, uint64_t scroll,
                    bool unknown);

protected:
  /** Рисует только видимые ticks, число итераций ограничено width widget. */
  void paintEvent(QPaintEvent *event) override;

private:
  /** inset_/scroll_/unknown_ — только текущая геометрия и честный scope
   * фрагмента. */
  int inset_ = 0;
  uint64_t scroll_ = 0;
  bool unknown_ = false;
};
} // namespace uniedit
#endif
