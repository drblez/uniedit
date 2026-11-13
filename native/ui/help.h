#ifndef UNIEDIT_HELP_H
#define UNIEDIT_HELP_H
#include <QString>
#include <cstdint>
#include <functional>
class QWidget;
namespace uniedit {
/** Место фокуса, для которого показывается справка по F1. */
enum class HelpTopic { General, Editor, Browse, Command, LineCommands, Results, Structure, Search, Panel, Files, Profile, Input, Scripts };
/** Определяет тему по виджету в фокусе, поднимаясь от него к родителям;
 * первый узнанный виджет задаёт тему. @param focus Виджет в фокусе либо nullptr.
 * @return General, если ни один предок не узнан. */
HelpTopic helpTopic(const QWidget *focus);
/** Составляет текст справки темы.
 * @param topic Тема; @param shortcut Текущее сочетание действия меню по UE_ACTION_*,
 * пустая строка — сочетание не назначено; @param mode Режим активной вкладки
 * («Полный буфер», «Рабочее окно», «Просмотр») либо пусто без вкладки.
 * @return Простой текст на русском. */
QString helpText(HelpTopic topic, const std::function<QString(uint64_t)> &shortcut, const QString &mode);
/** Показывает немодальную панель справки ISPF над parent; панель удаляется при закрытии.
 * @param parent Активное окно; @param topic Тема для заголовка; @param text Текст справки. */
void showHelp(QWidget *parent, HelpTopic topic, const QString &text);
/** Устанавливает на приложение фильтр F1 для диалогов и панелей, где сочетание
 * главного окна не действует. @param owner Владелец фильтра; @param show Показ справки. */
void installHelpKey(QWidget *owner, std::function<void()> show);
} // namespace uniedit
#endif
