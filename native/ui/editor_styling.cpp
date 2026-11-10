#include "editor_styling.h"
#include "terminal_theme.h"
#include "ScintillaEditBase.h"
#include <QtEndian>
#include <limits>

namespace uniedit {
ue_status decodePalette(const QByteArray &data, StylePalette &palette) {
    if (data.size() != 13 * 8)
        return UE_INVALID;
    StylePalette next;
    for (size_t i = 0; i < 13; i++) {
        const auto *p = reinterpret_cast<const unsigned char *>(data.constData() + i * 8);
        const auto rgb = qFromLittleEndian<quint32>(p);
        if (rgb > 0xffffff || (p[4] & ~7) || p[5] || p[6] || p[7])
            return UE_INVALID;
        next.colors[i] = rgb;
        next.attributes[i] = p[4];
    }
    palette = next;
    return UE_OK;
}
ue_status applyEditorPalette(ScintillaEditBase *editor, const StylePalette &palette) {
    if (!editor)
        return UE_INVALID;
    // Только container styling: никакой Lexilla/plugin не исполняется GUI-потоком.
    editor->send(SCI_SETILEXER, 0, 0);
    editor->send(SCI_CLEARDOCUMENTSTYLE);
    for (size_t i = 0; i < 13; i++) {
        const auto rgb = palette.colors[i];
        const auto bgr = ((rgb & 0xff) << 16) | (rgb & 0xff00) | ((rgb >> 16) & 0xff);
        editor->send(SCI_STYLESETFORE, i, bgr);
        const auto background = terminal::Background;
        editor->send(SCI_STYLESETBACK, i, ((background & 0xff) << 16) | (background & 0xff00) | ((background >> 16) & 0xff));
        editor->send(SCI_STYLESETBOLD, i, palette.attributes[i] & 1);
        editor->send(SCI_STYLESETITALIC, i, palette.attributes[i] & 2);
        editor->send(SCI_STYLESETUNDERLINE, i, palette.attributes[i] & 4);
    }
    return UE_OK;
}
ue_status applyEditorRoles(ScintillaEditBase *editor, uint64_t offset, const QByteArray &roles,
                           uint64_t length) {
    if (!editor || offset > length || uint64_t(roles.size()) > length - offset ||
        uint64_t(roles.size()) > UE_MAX_PAYLOAD_BYTES)
        return UE_INVALID;
    for (const unsigned char role : roles)
        if (role > 12)
            return UE_INVALID;
    editor->send(SCI_STARTSTYLING, offset);
    editor->sends(SCI_SETSTYLINGEX, roles.size(), roles.constData());
    return UE_OK;
}
ue_status applyEditorFolds(ScintillaEditBase *editor, uint64_t first, const QByteArray &levels) {
    if (!editor || levels.size() % 4 || levels.size() > UE_MAX_PAYLOAD_BYTES)
        return UE_INVALID;
    const auto count = uint64_t(editor->send(SCI_GETLINECOUNT));
    const auto n = uint64_t(levels.size() / 4);
    if (first > count || n > count - first)
        return UE_INVALID;
    for (uint64_t i = 0; i < n; i++)
        if (qFromLittleEndian<quint32>(levels.constData() + i * 4) >
            uint32_t(std::numeric_limits<int>::max()))
            return UE_INVALID;
    for (uint64_t i = 0; i < n; i++)
        editor->send(SCI_SETFOLDLEVEL, first + i,
                     qFromLittleEndian<quint32>(levels.constData() + i * 4));
    return UE_OK;
}
} // namespace uniedit
