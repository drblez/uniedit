#ifndef UNIEDIT_RESULTS_PANEL_H
#define UNIEDIT_RESULTS_PANEL_H
#include "results_model.h"
#include <QDockWidget>
#include <unordered_map>
class QTabWidget;
namespace uniedit {
class ResultsView;
/** Нижний dock независимых наборов; Qt владеет только metadata/preview. */
class ResultsPanel final : public QDockWidget {
  public:
    /** @param sink Ограниченная очередь запросов страниц/повтора/навигации.
     * @param parent MainWindow владеет dock и всеми дочерними widgets. */
    ResultsPanel(NativeEventSink sink, QWidget *parent);
    /** @param payload LE ResultsState schema 1.
     * @return UE_OK либо invalid/stale/resource; новый ID создаёт отдельную вкладку. */
    ue_status applyState(const QByteArray &payload);
    /** @param payload LE ResultsPage schema 1, направляется только совпавшему ID.
     * @return UE_OK либо stale/invalid/resource; файлового I/O нет. */
    ue_status applyPage(const QByteArray &payload);
    /** @param id Набор, уже отменённый/освобождённый Go coordinator.
     * @param generation Точное поколение его дискового store.
     * @return UE_OK либо stale; удаляет только native preview и вкладку. */
    ue_status closeSet(uint64_t id, uint64_t generation);
    /** Применяет bounded соседей только к той же native вкладке.
     * @param payload JSON id/generation/text с uint64 строками, без file I/O.
     * @return UE_OK либо stale/invalid. */
    ue_status applyContext(const QByteArray &payload);
  private:
    /** QObject-дети и map принадлежат GUI-потоку; числа наборов не ограничены константой. */
    NativeEventSink sink_;
    QTabWidget *tabs_;
    std::unordered_map<uint64_t, ResultsView *> sets_;
};
} // namespace uniedit
#endif
