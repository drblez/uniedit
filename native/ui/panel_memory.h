#ifndef UNIEDIT_PANEL_MEMORY_H
#define UNIEDIT_PANEL_MEMORY_H
#include "scintilla_view.h"
#include <QJsonObject>
#include <QJsonValue>
#include <QString>
class QDialog;
class QHeaderView;
namespace uniedit {
/** Подключает запоминание значений панели: при первом показе подставляет сохранённые
 * значения, при закрытии запоминает текущие. Запоминаются QCheckBox, QComboBox и
 * QSpinBox с objectName, а QLineEdit — только со свойством «uniedit-remember»;
 * элемент со свойством «uniedit-transient» не запоминается. Ключ — objectName панели.
 * @param dialog Панель; фильтр событий принадлежит ей. */
void installPanelMemory(QDialog *dialog);
/** @return Сохранённое значение поля field панели panel либо undefined. */
QJsonValue rememberedValue(const QString &panel, const QString &field);
/** Запоминает значение поля и при изменении передаёт состояние в Go.
 * @param panel Ключ панели; @param field Ключ поля; @param value Значение JSON. */
void rememberValue(const QString &panel, const QString &field, const QJsonValue &value);
/** Задаёт очередь событий для UE_EVENT_PANEL_STATE. @param sink Очередь окна. */
void setPanelMemorySink(NativeEventSink sink);
/** Заменяет запомненные значения сохранёнными в профиле. @param dialogs Объект
 * «панель → {поле → значение}». */
void loadPanelMemory(const QJsonObject &dialogs);
/** @return Копия текущих настроек панелей для финального checkpoint; GUI-поток. */
QJsonObject panelMemorySnapshot();
/** Запоминает ширины/порядок колонок и применяет их также после загрузки профиля.
 * @param header Заимствованный заголовок таблицы/дерева; удаление снимает регистрацию.
 * @param key Стабильное имя пользовательской таблицы, без данных документа. */
void installHeaderMemory(QHeaderView *header,const QString &key);
} // namespace uniedit
#endif
