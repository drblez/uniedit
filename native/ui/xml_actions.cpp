#include "main_window.h"
#include "search_dialog.h"
#include <QCheckBox>
#include <QMenu>
#include <QPushButton>

namespace uniedit {
void MainWindow::xmlActions(QMenu *structure) {
  // Подменю XML в меню «Структура»; XPath и обновление дерева XML собраны
  // здесь, «Раскрыть всё и сбросить фильтры» стоит в самом меню «Структура».
  auto *menu = structure->addMenu(QStringLiteral("XML"));
  action(menu, UE_ACTION_XML_VALIDATE, QStringLiteral("Проверить XML"), {});
  action(menu, UE_ACTION_XML_FORMAT,
         QStringLiteral("Безопасно форматировать XML"), {});
  menu->addSeparator();
  action(menu, UE_ACTION_XML_TEXT, QStringLiteral("Найти в тексте…"), {});
  action(menu, UE_ACTION_XML_ATTRIBUTES, QStringLiteral("Найти в атрибутах…"),
         {});
  action(menu, UE_ACTION_XPATH, QStringLiteral("XPath…"), {});
  menu->addSeparator();
  action(menu, UE_ACTION_XML_FOLD,
         QStringLiteral("Свернуть элемент под курсором"), {});
  action(menu, UE_ACTION_XML_TREE, QStringLiteral("Обновить дерево XML"), {});
}
void SearchDialog::xmlMode(bool attributes) {
  filterMode(false);
  setPatternCaption(attributes?QStringLiteral("Текст в атрибутах XML:"):QStringLiteral("Текст в XML:"));
  setProperty("uniedit-memory-key",attributes?"xml-attributes-search":"xml-text-search");
  sensitive_->setChecked(true);
  sensitive_->setEnabled(false);
  sensitive_->setProperty("uniedit-transient",true);
  // Строка «Параметры» скрыта целиком: регистр в структурном поиске всегда
  // учитывается, остальные флажки скрыл фильтр (макет 7).
  hideRow(sensitive_);
  setTitle(attributes ? QStringLiteral("Поиск в атрибутах XML")
                      : QStringLiteral("Поиск в тексте XML"));
  all_->setText(executeShortcutName()+QStringLiteral("=Найти"));
}
} // namespace uniedit
