#ifndef UNIEDIT_ACTIONS_H
#define UNIEDIT_ACTIONS_H

#include "scintilla_view.h"
#include <QByteArray>
#include <QString>

namespace uniedit {
/**
 * Создаёт принадлежащий получателю снимок native-позиций без чтения текста.
 * @param editor Виджет той же ревизии; не передаёт владение.
 * @param payload Выходной handle 32-byte LE anchor/caret/viewport/xOffset.
 * @return UE_OK либо ошибка выделения; при успехе caller освобождает payload.
 */
ue_status captureEditorState(ScintillaEditBase *editor, ue_handle &payload);

/**
 * Передаёт действие над логическим документом, а не выполняет его в окне.
 * @param document Привязка действующей проекции, не меняется.
 * @param editor Источник локальных позиций; текст не заимствуется.
 * @param sink Ограниченная очередь; UE_OK передаёт ей владение payload.
 * @param action Идентификатор общего действия Go.
 * @return UE_OK, UE_BUSY либо ошибка создания owned payload.
 */
ue_status sendEditorAction(const NativeDocument &document, ScintillaEditBase *editor,
                           const NativeEventSink &sink, uint64_t action);

/** MIME собственного формата clipboard с байтами проекции, включая недопустимые единицы. */
inline constexpr char kProjectionMime[] = "application/x-uniedit-projection";

/**
 * Собирает разрешённый по ресурсам clipboard draft на GUI-потоке.
 * При Begin/Chunk/ошибке прежний clipboard сохраняется; только Commit публикует
 * полный draft. Байты проекции с недопустимыми единицами публикуются двумя
 * форматами: текстом с U+FFFD для других программ и kProjectionMime с исходными
 * байтами для вставки в uniedit. Объём задаёт фактический admission Go.
 */
class ClipboardTransfer final {
  public:
    /**
     * Выполняет один шаг атомарной передачи.
     * @param request Header со view/document/revision/generation и token в arg1.
     * Begin.arg0 — полный объём UTF-8; Chunk.arg0 — offset; Commit.arg0 — итог.
     * @param payload Заимствованная до возврата UTF-8 порция только для Chunk.
     * @return UE_OK либо ошибка/stale; ошибочный draft освобождается без публикации.
     */
    ue_status execute(const ue_request &request, const QByteArray &payload);

  private:
    /** reset уничтожает только неопубликованный draft. */
    void reset();
    /** validate проверяет очередную порцию UTF-8 с переносом незавершённого символа. */
    bool validate(const QByteArray &payload);
    /** binding_ удерживает идентичность единственного разрешённого transfer. */
    ue_request binding_{};
    /** draft_ содержит байты проекции нового clipboard после ресурсного допуска. */
    QByteArray draft_;
    /** received_ — уже принятые bytes, expected_ — обещанный полный размер. */
    uint64_t received_ = 0, expected_ = 0;
    /** remaining_/low_/high_ отличают корректный UTF-8 от overlong, surrogate и хвоста. */
    uint8_t remaining_ = 0, low_ = 0x80, high_ = 0xbf;
    /** valid_ сбрасывается первой недопустимой последовательностью draft. */
    bool valid_ = true;
    /** active_ отличает пустой разрешённый draft от отсутствующего transfer. */
    bool active_ = false;
};
} // namespace uniedit
#endif
