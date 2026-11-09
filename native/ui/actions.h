#ifndef UNIEDIT_ACTIONS_H
#define UNIEDIT_ACTIONS_H

#include "scintilla_view.h"
#include <QString>
#include <QStringDecoder>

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

/**
 * Собирает разрешённый по ресурсам clipboard draft на GUI-потоке.
 * При Begin/Chunk/ошибке прежний clipboard сохраняется; только Commit публикует
 * полный UTF-8. Объём задаёт фактический admission Go, не продуктовая константа.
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
    /** draft_ содержит только новый clipboard после ресурсного допуска. */
    QString draft_;
    /** decoder_ переносит UTF-8 → UTF-16 состояние между chunks. */
    QStringDecoder decoder_{QStringDecoder::Utf8};
    /** received_ — уже принятые bytes, expected_ — обещанный полный размер. */
    uint64_t received_ = 0, expected_ = 0;
    /** remaining_/low_/high_ запрещают незавершённый UTF-8, overlong и surrogate. */
    uint8_t remaining_ = 0, low_ = 0x80, high_ = 0xbf;
    /** active_ отличает пустой разрешённый draft от отсутствующего transfer. */
    bool active_ = false;
};
} // namespace uniedit
#endif
