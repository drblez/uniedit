#ifndef UNIEDIT_STRUCTURE_MODEL_H
#define UNIEDIT_STRUCTURE_MODEL_H
#include "scintilla_view.h"
#include <QAbstractItemModel>
#include <QDockWidget>
#include <QTimer>
#include <optional>
#include <vector>
class QTreeView;
class QLabel;
namespace uniedit {
/** Один bounded preview, full name/path остаются в Go/disk cache. */
struct StructureRow {
  uint64_t id = 0;
  QString name, kind;
  bool children = false;
};
/** Metadata одной страницы, uint64 не преобразуются в double. */
struct StructurePage {
  uint64_t document = 0, root = 0, revision = 0, generation = 0, parent = 0,
           up = 0, first = 0, total = 0;
  QString title, status;
  std::vector<StructureRow> rows;
};
/** Ленивая модель: текущий parent и ≤128 детей. Раскрытие запрашивает другую
 * страницу вместо загрузки DOM. QModelIndex содержит лишь bounded row index. */
class StructureModel final : public QAbstractItemModel {
public:
  /** @param parent QObject владелец модели. */
  explicit StructureModel(QObject *parent = nullptr)
      : QAbstractItemModel(parent) {}
  /** @param row Локальный ordinal; @param column Единственная колонка.
   * @param parent Root/current parent; @return bounded index либо invalid. */
  QModelIndex index(int row, int column,
                    const QModelIndex &parent = {}) const override;
  /** @param child Bounded index; @return current parent либо invalid. */
  QModelIndex parent(const QModelIndex &child) const override;
  /** @param parent Уровень модели; @return 0/1/число детей≤128. */
  int rowCount(const QModelIndex &parent = {}) const override;
  /** @param parent Не используется; @return одна колонка. */
  int columnCount(const QModelIndex &parent = {}) const override;
  /** @param index Bounded item; @param role Qt роль.
   * @return Plain preview/opaque ID без файлового I/O. */
  QVariant data(const QModelIndex &index,
                int role = Qt::DisplayRole) const override;
  /** @param page Полностью проверенная owned порция; обновляет только preview.
   */
  void apply(StructurePage page);
  /** @return Metadata текущей страницы. */
  const StructurePage &page() const { return page_; }

private:
  /** Единственная resident страница, не все узлы документа. */
  StructurePage page_;
};
/** Dock навигации дерева/XPath, численные события через общий bounded sink. */
class StructureDock final : public QDockWidget {
public:
  /** @param sink Bounded numeric event queue; @param parent QObject владелец.
   */
  StructureDock(NativeEventSink sink, QWidget *parent);
  /** @param payload Bounded schema 1 page со строковыми uint64.
   * @return UE_OK либо invalid; ошибочная порция не меняет старую модель. */
  ue_status apply(const QByteArray &payload);
  /** Очищает session preview/pending события до освобождения Go admission. */
  void clear();

private:
  /** QObject дети и numeric pending принадлежат только GUI thread. */
  StructureModel *model_;
  QTreeView *tree_;
  QLabel *status_;
  NativeEventSink sink_;
  std::optional<ue_event> pending_;
  QTimer retry_;
  /** Передаёт action/node/first, сохраняя единственный undelivered numeric
   * event. */
  void send(uint64_t action, uint64_t node, uint64_t first = 0);
  /** Возвращает выбранный opaque ID либо текущий parent. */
  uint64_t selected() const;
};
} // namespace uniedit
#endif
