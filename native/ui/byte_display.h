#ifndef UNIEDIT_BYTE_DISPLAY_H
#define UNIEDIT_BYTE_DISPLAY_H
#include <QByteArray>
#include <QList>
#include <QPair>
#include <QString>
#include <vector>

namespace uniedit {
/** ByteDisplay — экранный текст байтов проекции для Browse и панели результатов.
 * text — корректные символы как есть; управляющие C0 (кроме TAB), DEL, C1, LS и PS —
 * мнемоники, недопустимые байты — блоки xHH, как в Scintilla режима Edit.
 * utf16 — индекс в text для каждой границы байта 0..size, -1 внутри символа.
 * blobs — полуоткрытые UTF-16 диапазоны text, которые рисуются инвертированным блоком. */
struct ByteDisplay {
    QString text;
    std::vector<int> utf16;
    QList<QPair<int, int>> blobs;
};

/** Строит экранный текст; единицы выделяются по правилам Go utf8.DecodeRune, поэтому
 * каждый недопустимый байт — отдельная единица, а границы совпадают с границами Go.
 * @param bytes Заимствованные байты проекции, любые.
 * @return Текст, карта границ и блоки; исходные байты не меняются. */
ByteDisplay displayBytes(const QByteArray &bytes);

/** @param bytes Байты проекции, разбираемые по правилам Go utf8.DecodeRune.
 * @param offset Позиция 0..size.
 * @return Начало единицы, содержащей offset; offset — граница, если результат равен ему. */
int unitStart(const QByteArray &bytes, int offset);
} // namespace uniedit
#endif
