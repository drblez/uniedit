#include "main_window.h"
#include "search_dialog.h"
#include <QCheckBox>
#include <QMenu>
#include <QPushButton>

namespace uniedit {
void MainWindow::jsonActions(QMenu *structure) {
  // Подменю по форматам в меню «Структура»: «Раскрыть всё и сбросить
  // фильтры» общее для JSON и XML и стоит в самом меню «Структура».
  auto *menu = structure->addMenu(QStringLiteral("JSON"));
  action(menu, UE_ACTION_JSON_VALIDATE, QStringLiteral("Проверить JSON"), {});
  action(menu, UE_ACTION_JSON_FORMAT, QStringLiteral("Форматировать JSON"), {});
  menu->addSeparator();
  action(menu, UE_ACTION_JSON_KEYS, QStringLiteral("Найти в ключах…"), {});
  action(menu, UE_ACTION_JSON_VALUES, QStringLiteral("Найти в значениях…"), {});
  menu->addSeparator();
  action(menu, UE_ACTION_FOLD_BLOCK,
         QStringLiteral("Свернуть блок под курсором"), {});
  action(menu, UE_ACTION_JSON_TREE, QStringLiteral("Обновить дерево JSON"), {});
  auto *lines = structure->addMenu(QStringLiteral("JSON Lines"));
  action(lines, UE_ACTION_JSONL_VALIDATE, QStringLiteral("Проверить JSON Lines"),
         {});
  action(lines, UE_ACTION_JSONL_FORMAT,
         QStringLiteral("Форматировать JSON Lines"), {});
}
void SearchDialog::jsonMode(bool keys) {
  filterMode(false);
  setPatternCaption(keys?QStringLiteral("Текст в ключах JSON:"):QStringLiteral("Текст в значениях JSON:"));
  setProperty("uniedit-memory-key",keys?"json-keys-search":"json-values-search");
  sensitive_->setChecked(true);
  sensitive_->setEnabled(false);
  sensitive_->setProperty("uniedit-transient",true);
  // Строка «Параметры» скрыта целиком: регистр в структурном поиске всегда
  // учитывается, остальные флажки скрыл фильтр (макет 7).
  hideRow(sensitive_);
  setTitle(keys ? QStringLiteral("Поиск в ключах JSON")
                : QStringLiteral("Поиск в значениях JSON"));
  all_->setText(executeShortcutName()+QStringLiteral("=Найти"));
}
} // namespace uniedit
