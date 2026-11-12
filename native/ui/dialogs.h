#ifndef UNIEDIT_DIALOGS_H
#define UNIEDIT_DIALOGS_H

#include "scintilla_view.h"
#include <QDialog>
#include <QObject>
#include <QPointer>
#include <QTimer>

namespace uniedit {
/**
 * Владеет одним неблокирующим запросом пользователя и его pending result.
 * Вложенный Qt event loop не удерживает Go action actor и не останавливает WAL.
 */
class Dialogs final : public QObject {
  public:
    /**
     * Создаёт controller без показа окна.
     * @param parent Окно-владелец QObject и будущих modal dialogs.
     * @param sink Ограниченная очередь результатов; UE_BUSY удерживает выбор.
     */
    Dialogs(QWidget *parent, NativeEventSink sink);
    /**
     * Открывает один dialog и возвращает управление GUI сразу.
     * @param request Binding и request_id correlation token; arg0 — kind 1..13,
     * включая 13 для запоминаемого числа строк контекста.
     * @param payload Заимствованный UTF-8 filename/message, без NUL.
     * @return UE_OK, UE_BUSY либо invalid/resource; файловой публикации здесь нет.
     */
    ue_status open(const ue_request &request, const QByteArray &payload);
    /** Отменяет открытый dialog; pending result доставляется с choice=0. */
    void cancel();

  private:
    /** complete удерживает выбор до свободного кредита очереди. */
    void complete(uint64_t choice, QString text = {});
    /** pump отправляет максимум один owned result, не теряя его при UE_BUSY. */
    void pump() noexcept;
    /** sink_ принимает владение payload только при UE_OK. */
    NativeEventSink sink_;
    /** parent_ — QWidget для оконной модальности, не дополнительный владелец. */
    QPointer<QWidget> parent_;
    /** dialog_ живёт до Qt DeleteOnClose, QPointer не удерживает dangling pointer. */
    QPointer<QDialog> dialog_;
    /** timer_ повторяет только доставку результата, не пользовательскую операцию. */
    QTimer timer_;
    /** binding_ хранит только header идентичности, payload_handle не читается. */
    ue_request binding_{};
    /** text_ — принадлежащие controller filename/ответ до единственной доставки. */
    QString text_;
    /** choice_ — безопасный enum результата; pending_ отделяет его от открытого окна. */
    uint64_t choice_ = 0;
    bool pending_ = false;
};
} // namespace uniedit
#endif
