#ifndef UNIEDIT_SEARCH_TRANSFER_H
#define UNIEDIT_SEARCH_TRANSFER_H
#include "scintilla_view.h"
#include <QObject>
#include <QPointer>
#include <QTimer>
namespace uniedit {
class SearchDialog;
/** Владеет одним query transfer: native document остаётся замороженным до
 * admitted bounded чтения Go либо явной отмены. Файлового I/O здесь нет. */
class SearchTransfer final : public QObject {
  public:
    /** @param parent Окно-владелец; @param sink Bounded owned event queue. */
    SearchTransfer(QWidget *parent, NativeEventSink sink);
    /** @param request Binding/token и arg0=начать с дисковой области.
     * @param current Доступен текущий буфер; @param opened Есть открытые буферы.
     * @return UE_OK либо busy/invalid; открывает немодальный event loop диалога. */
    ue_status open(const ue_request &request, bool current, bool opened);
    /** @param token Точный request_id открывшего диалог request.
     * @param credit Допущенный RAM peak; @param reply Получает owned metadata payload.
     * @return UE_OK либо stale/resource; pattern передаётся отдельно порциями. */
    ue_status grant(uint64_t token, uint64_t credit, ue_event &reply);
    /** @param token Точный query token; @param offset UTF-16 cursor.
     * @param reply Owned UTF-8 payload, arg0=следующий cursor, arg1=EOF.
     * @param replacement Читать шаблон замены вместо pattern.
     * @return UE_OK либо stale/invalid/resource; порция ≤64 КиБ. */
    ue_status read(uint64_t token, uint64_t offset, ue_event &reply, bool replacement = false);
    /** @param token Точный query token; @param decision 0 done, 1 retry, 2 cancel.
     * @param message UTF-8 plain-text причина retry без query/пути в диагностике.
     * @return UE_OK либо stale/invalid; после done/cancel освобождает QObject. */
    ue_status resolve(uint64_t token, uint64_t decision, const QByteArray &message);
  private:
    /** Binding/единственный pending event принадлежат GUI-потоку. */
    QPointer<SearchDialog> dialog_;
    ue_request binding_{};
    NativeEventSink sink_;
    QTimer retry_;
    ue_event event_{};
    /** Metadata остаётся повторно читаемой при временном отказе payload slot. */
    QByteArray metadata_;
    bool pending_ = false, cancelled_ = false, disposing_ = false;
    /** Ставит единственное budget/cancel event, не создавая неограниченную очередь. */
    void stage(uint64_t kind, uint64_t upper);
    /** Повторяет недоставленный event при backpressure. */
    void flush();
};
} // namespace uniedit
#endif
