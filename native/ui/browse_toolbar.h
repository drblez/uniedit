#ifndef UNIEDIT_BROWSE_TOOLBAR_H
#define UNIEDIT_BROWSE_TOOLBAR_H
#include <QWidget>
class QAction;
namespace uniedit {
/** Общие QAction меню и панели сохраняют единый допуск команд Go. */
class BrowseToolbar final : public QWidget {
  public:
    /** Создаёт панель без I/O и собственного состояния документа.
     * @param parent Qt владелец widget.
     * @param open Глобальное открытие Browse; @param follow Включение наблюдения.
     * @param scroll Независимая автопрокрутка; @param edit Подготовка Edit.
     * Результат — кнопки общих действий, не копии их состояния/обработчиков. */
    BrowseToolbar(QWidget *parent,QAction *open,QAction *follow,QAction *scroll,QAction *edit);
};
} // namespace uniedit
#endif
