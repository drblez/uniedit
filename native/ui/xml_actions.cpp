#include "main_window.h"
#include "search_dialog.h"
#include <QCheckBox>
#include <QMenuBar>
#include <QPushButton>

namespace uniedit {
void MainWindow::xmlActions() {
  auto *menu = menuBar()->addMenu(QStringLiteral("XML"));
  action(menu, UE_ACTION_XML_VALIDATE, QStringLiteral("Проверить XML"), {});
  action(menu, UE_ACTION_XML_FORMAT,
         QStringLiteral("Безопасно форматировать XML"), {});
  action(menu, UE_ACTION_XML_TEXT, QStringLiteral("Найти в тексте…"), {});
  action(menu, UE_ACTION_XML_ATTRIBUTES, QStringLiteral("Найти в атрибутах…"),
         {});
  action(menu, UE_ACTION_XML_FOLD,
         QStringLiteral("Свернуть элемент под курсором"), {});
  action(menu, UE_ACTION_UNFOLD_ALL,
         QStringLiteral("Раскрыть всё и сбросить фильтры"), {});
}
void SearchDialog::xmlMode(bool attributes) {
  filterMode(false);
  sensitive_->setChecked(true);
  sensitive_->setEnabled(false);
  sensitive_->hide();
  setWindowTitle(attributes ? QStringLiteral("Поиск в атрибутах XML")
                            : QStringLiteral("Поиск в тексте XML"));
  all_->setText(QStringLiteral("Найти"));
}
} // namespace uniedit
