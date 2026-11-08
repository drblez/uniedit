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
    FileDialog(QWidget *parent, NativeEventSink sink);
    ue_status open();
    ue_status enqueue(QStringList paths);
    bool ready() const;
    ue_status acknowledge(uint64_t token);
    void cancel();
    static bool local(const QUrl &url);

  private:
    QWidget *window_;
    NativeEventSink sink_;
    QPointer<QFileDialog> dialog_;
    QStringList pending_;
    qsizetype next_ = 0;
    QTimer timer_;
    ue_status failure_ = UE_OK;
    uint64_t awaiting_ = 0;
    void pump() noexcept;
};
} // namespace uniedit
#endif
