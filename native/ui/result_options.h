#ifndef UNIEDIT_RESULT_OPTIONS_H
#define UNIEDIT_RESULT_OPTIONS_H
#include <QWidget>
#include <functional>
class QPlainTextEdit;
namespace uniedit {
/** P2 controls не содержат ни matcher, ни доступа к исходным файлам. */
class ResultOptions final : public QWidget {
public:
  /** @param parent QObject владелец; @param action false фильтр, true соседи.
   */
  ResultOptions(QWidget *parent, std::function<void(bool)> action);
  /** @param text Plain preview подтверждённых соседей/явной недоступности.
   * Обновляет только bounded панель контекста, не модель исходной выдачи. */
  void context(const QString &text);

private:
  /** preview_ — ограниченная текстовая панель, не DOM/source buffer. */
  QPlainTextEdit *preview_;
};
} // namespace uniedit
#endif
