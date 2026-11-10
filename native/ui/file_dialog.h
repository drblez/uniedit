#ifndef UNIEDIT_FILE_DIALOG_H
#define UNIEDIT_FILE_DIALOG_H
#include "scintilla_view.h"
#include <QList>
#include <QObject>
#include <QPointer>
#include <QStringList>
#include <QTimer>
#include <QUrl>
class QFileDialog;
class QWidget;
namespace uniedit {
// Qt владеет списком выбранных имён. Отправка по одному пути с backpressure;
// source I/O/проверку версии выполняет Go worker, не GUI.
class FileDialog final : public QObject {
  public:
/** Создаёт асинхронный picker без открытия источника.
 * @param parent QObject/оконный владелец.
 * @param sink Очередь owned UTF-8 путей с backpressure. */
    FileDialog(QWidget *parent, NativeEventSink sink);
/** Показывает локальный readonly QFileDialog без блокировки actor/WAL.
 * @return UE_OK либо UE_BUSY при незавершённой прежней передаче. */
    ue_status open();
/** Принимает список путей для последовательной отправки.
 * @param paths Owned Qt список абсолютных локальных имён без NUL/URI.
 * @return UE_OK, UE_BUSY либо UE_INVALID; проверка source остаётся у worker. */
    ue_status enqueue(QStringList paths);
/** @return Нет ли открытого dialog, pending путей и ожидаемого ACK. */
    bool ready() const;
/** Возвращает кредит одного переданного пути.
 * @param token Точный ненулевой token события OpenPath.
 * @return UE_OK либо UE_STALE_REVISION; только успех открывает следующий путь. */
    ue_status acknowledge(uint64_t token);
/** Закрывает picker и забывает ещё не переданные пути, не закрывая уже открытые документы. */
    void cancel();
/** Проверяет допустимость локального URL без файлового I/O.
 * @param url Проверяемый file URL без удалённого host.
 * @return true для абсолютного UTF-8 пути; symlink/права проверяет worker. */
    static bool local(const QUrl &url);

  private:
/** window_/dialog_ заимствуют QObject lifetime, sink_ принимает owned события;
 * pending_/next_ хранят оставшиеся пути, timer_ повторяет доставку, failure_
 * и awaiting_ удерживают единственный исход и token до ACK. */
    QWidget *window_;
    NativeEventSink sink_;
    QPointer<QFileDialog> dialog_;
    QStringList pending_;
    qsizetype next_ = 0;
    QTimer timer_;
    ue_status failure_ = UE_OK;
    uint64_t awaiting_ = 0;
/** Отправляет один owned путь, сохраняя очередь при UE_BUSY и ожидая token ACK. */
    void pump() noexcept;
};
} // namespace uniedit
#endif
