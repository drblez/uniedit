#ifndef UNIEDIT_BROWSE_NAVIGATION_H
#define UNIEDIT_BROWSE_NAVIGATION_H
#include "bridge.h"
#include <QScrollBar>
#include <QTimer>
#include <functional>
namespace uniedit {
/** Глобальная полоса передаёт лишь нормализованную позицию; файл принадлежит Go. */
class BrowseNavigation final : public QScrollBar {
  public:
    /** Scale — переносимая шкала Qt, независимая от размера файла. */
    static constexpr uint64_t Scale = 1000000;
    /** Создаёт полосу без чтения документа.
     * @param parent QObject владелец.
     * @param seek Callback: нормализованный offset; UE_BUSY сохраняет последний запрос.
     * Результат — готовый скрытый widget с ограниченной очередью одного запроса. */
    BrowseNavigation(QWidget *parent, std::function<ue_status(uint64_t)> seek);
    /** Показывает metadata текущего документа без перемещения логического cursor.
     * @param handle Уникальный native handle; смена отменяет недоставленный drag.
     * @param total Полный raw размер, uint64.
     * @param position Точная raw позиция, не больше total.
     * @param normalized Проверенная Go позиция 0..Scale.
     * @param shown Требуется ли полоса для текущего режима.
     * Результат — обновлённый UI; сигнал valueChanged не отправляется. */
    void metrics(ue_handle handle, uint64_t total, uint64_t position, uint64_t normalized, bool shown);
  private:
    /** seek_ принадлежит shell; не хранит document/text pointers. */
    std::function<ue_status(uint64_t)> seek_;
    /** timer_ коалесцирует drag и повторяет только UE_BUSY. */
    QTimer timer_;
    /** handle_ и pending_ ограничивают запрос одной активной вкладкой. */
    ue_handle handle_ = 0;
    uint64_t pending_ = 0;
};
} // namespace uniedit
#endif
