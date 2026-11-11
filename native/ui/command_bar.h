#ifndef UNIEDIT_COMMAND_BAR_H
#define UNIEDIT_COMMAND_BAR_H
#include "scintilla_view.h"
#include <QPlainTextEdit>
#include <QPointer>
#include <QStringList>
#include <QTimer>
#include <QWidget>
class QLabel;
class QToolBar;
namespace uniedit {
/** Необязательный Command ===> ввод с admitted порционным UTF-8 transfer. */
class CommandBar final : public QWidget {
public:
  /** @param parent QObject-владелец; @param sink Bounded native очередь.
   * @param binding Возвращает active view/document/revision без файлового I/O.
   */
  CommandBar(QWidget *parent, NativeEventSink sink,
             std::function<ue_request()> binding);
  /** Выполняет Toggle/Grant/Read/Resolve.
   * @param request Token/credit/cursor/outcome операции; @param payload
   * Безопасный статус.
   * @param reply Получает owned UTF-8 chunk/next/done.
   * @return UE_OK либо invalid/stale/busy/resource, исходный документ не
   * меняется. */
  ue_status execute(const ue_request &request, const QByteArray &payload,
                    ue_event &reply);

protected:
  /** Enter/Up/Down/Tab принадлежат только command input, не редактируемому
   * root. */
  bool eventFilter(QObject *object, QEvent *event) override;

private:
  /** input_/message_ принадлежат QWidget-дереву; текст не записывается на диск.
   */
  QPlainTextEdit *input_;
  QLabel *message_;
  NativeEventSink sink_;
  std::function<ue_request()> binding_;
  /** retry_ удерживает один недоставленный numeric event при UE_BUSY. */
  QTimer retry_;
  ue_event staged_{};
  bool pending_ = false, granted_ = false;
  uint64_t token_ = 0, upper_ = 0, blocks_ = 0;
  /** frozen_/history_ — admitted Qt copies только текущего сеанса. */
  QString frozen_, draft_;
  QStringList history_;
  qsizetype historyIndex_ = 0;
  /** submit/flush не передают query bytes до Go admission. */
  void submit();
  void flush();
  /** recall/complete меняют только локальный input document. */
  void recall(bool previous);
  void complete();
  /** host возвращает QToolBar, в который вложено поле, либо nullptr. */
  QToolBar *host() const;
};
} // namespace uniedit
#endif
