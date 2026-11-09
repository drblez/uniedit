#ifndef UNIEDIT_EDITOR_STYLING_H
#define UNIEDIT_EDITOR_STYLING_H
#include "bridge.h"
#include <QByteArray>
#include <array>
class ScintillaEditBase;
namespace uniedit {
/** Общая палитра семантических ролей; текст, история и lexer ей не принадлежат. */
struct StylePalette {
    /** colors содержит RGB foreground для ролей 0..12. */
    std::array<uint32_t, 13> colors{};
    /** attributes содержит биты bold=1, italic=2, underline=4 каждой роли. */
    std::array<uint8_t, 13> attributes{};
};
/**
 * Проверяет и декодирует палитру из 13 записей по 8 bytes LE.
 * @param data Заимствованный payload: RGB uint32, flags uint8, три нулевых bytes.
 * @param palette Получает полную палитру только после проверки всех записей.
 * @return UE_OK либо UE_INVALID; частичная палитра не публикуется.
 */
ue_status decodePalette(const QByteArray &data, StylePalette &palette);
/**
 * Устанавливает container styling и цвета; сам lexer не запускается.
 * @param editor Виджет текущей проекции, заимствован на GUI thread.
 * @param palette Проверенная палитра семантических ролей.
 * @return UE_OK либо UE_INVALID; текст и native undo не меняются.
 */
ue_status applyEditorPalette(ScintillaEditBase *editor, const StylePalette &palette);
/**
 * Применяет ограниченную порцию семантических ролей к UTF-8 bytes проекции.
 * @param editor Заимствованный виджет на GUI thread.
 * @param offset Нулевая локальная UTF-8 byte позиция первой роли.
 * @param roles Заимствованные byte IDs 0..12, не более ABI payload.
 * @param length Полная длина текущей проекции для проверки диапазона.
 * @return UE_OK либо UE_INVALID; style-only не создаёт edit proposal.
 */
ue_status applyEditorRoles(ScintillaEditBase *editor, uint64_t offset, const QByteArray &roles,
                           uint64_t length);
/**
 * Применяет fold levels общего baseline к локальным строкам.
 * @param editor Заимствованный виджет на GUI thread.
 * @param first Первая локальная строка с нуля.
 * @param levels Заимствованный массив uint32 LE, не более ABI payload.
 * @return UE_OK либо UE_INVALID; проверка всего диапазона предшествует применению.
 */
ue_status applyEditorFolds(ScintillaEditBase *editor, uint64_t first, const QByteArray &levels);
} // namespace uniedit
#endif
