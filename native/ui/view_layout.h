#ifndef UNIEDIT_VIEW_LAYOUT_H
#define UNIEDIT_VIEW_LAYOUT_H
#include <cstdint>
class ScintillaEditBase;
namespace uniedit {
/** Возвращает byte offset начала верхней экранной строки, включая soft wrap.
 * @param editor Заимствованный GUI-виджет с готовой проекцией.
 * @return UTF-8 offset в проекции; текст и выделение не меняются. */
uint64_t editorViewportOffset(ScintillaEditBase *editor);
/** Восстанавливает верхнюю экранную строку без перемещения каретки.
 * @param editor Заимствованный GUI-виджет.
 * @param offset Проверенный UTF-8 offset внутри проекции.
 * @param horizontal Горизонтальная позиция в pixels; при переносе игнорируется.
 * Текст, выделение и история не меняются. */
void scrollEditorViewport(ScintillaEditBase *editor, uint64_t offset, uint64_t horizontal);
/** Включает перенос по символам у края текстовой области.
 * @param editor Заимствованный GUI-виджет.
 * @param enabled true — перенос, false — горизонтальная прокрутка.
 * Сохраняет текст, выделение и верхнюю позицию; не создаёт Undo. */
void setEditorWrap(ScintillaEditBase *editor, bool enabled);
}
#endif
