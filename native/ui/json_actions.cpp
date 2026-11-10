#include "main_window.h"
#include "search_dialog.h"
#include <QCheckBox>
#include <QMenuBar>
#include <QPushButton>

namespace uniedit {
void MainWindow::jsonActions() {
  auto *menu = menuBar()->addMenu(QStringLiteral("JSON"));
  action(menu, UE_ACTION_JSON_VALIDATE, QStringLiteral("Проверить JSON"), {});
  action(menu, UE_ACTION_JSON_FORMAT, QStringLiteral("Форматировать JSON"), {});
  action(menu, UE_ACTION_JSON_KEYS, QStringLiteral("Найти в ключах…"), {});
  action(menu, UE_ACTION_JSON_VALUES, QStringLiteral("Найти в значениях…"), {});
  action(menu, UE_ACTION_FOLD_BLOCK,
         QStringLiteral("Свернуть блок под курсором"), {});
  action(menu, UE_ACTION_UNFOLD_ALL,
         QStringLiteral("Раскрыть всё и сбросить фильтры"), {});
  menu->addSeparator();
  action(menu, UE_ACTION_JSONL_VALIDATE, QStringLiteral("Проверить JSON Lines"),
         {});
  action(menu, UE_ACTION_JSONL_FORMAT,
         QStringLiteral("Форматировать JSON Lines"), {});
}
void SearchDialog::jsonMode(bool keys) {
  filterMode(false);
  sensitive_->setChecked(true);
  sensitive_->setEnabled(false);
  sensitive_->hide();
  setWindowTitle(keys ? QStringLiteral("Поиск в ключах JSON")
                      : QStringLiteral("Поиск в значениях JSON"));
  all_->setText(QStringLiteral("Найти"));
}
} // namespace uniedit
