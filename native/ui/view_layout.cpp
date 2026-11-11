#include "view_layout.h"
#include "ScintillaEditBase.h"
#include <algorithm>

namespace uniedit {
uint64_t editorViewportOffset(ScintillaEditBase *editor) {
    const auto first = editor->send(SCI_GETFIRSTVISIBLELINE);
    const auto documentLine = editor->send(SCI_DOCLINEFROMVISIBLE, first);
    auto position = editor->send(SCI_POSITIONFROMLINE, documentLine);
    if (editor->send(SCI_GETWRAPMODE) != SC_WRAP_NONE) {
        int inset = int(editor->send(SCI_GETMARGINLEFT));
        for (int margin = 0; margin < 5; ++margin)
            inset += int(editor->send(SCI_GETMARGINWIDTHN, margin));
        const auto shown = editor->send(SCI_POSITIONFROMPOINTCLOSE, inset + 1, 1);
        if (shown >= 0) position = shown;
    }
    return uint64_t(std::max<sptr_t>(0, position));
}
void scrollEditorViewport(ScintillaEditBase *editor, uint64_t offset, uint64_t horizontal) {
    const auto line = editor->send(SCI_LINEFROMPOSITION, offset);
    editor->send(SCI_SETFIRSTVISIBLELINE, editor->send(SCI_VISIBLEFROMDOCLINE, line));
    if (editor->send(SCI_GETWRAPMODE) != SC_WRAP_NONE) {
        // ScrollRange завершает нужную раскладку, не меняя anchor/caret.
        editor->send(SCI_SCROLLRANGE, offset, offset);
        const auto y = editor->send(SCI_POINTYFROMPOSITION, 0, offset);
        const auto height = std::max<sptr_t>(1, editor->send(SCI_TEXTHEIGHT, line));
        editor->send(SCI_LINESCROLL, 0, y / height);
        horizontal = 0;
    }
    editor->send(SCI_SETXOFFSET, horizontal);
}
void setEditorWrap(ScintillaEditBase *editor, bool enabled) {
    const auto top = editorViewportOffset(editor);
    const auto horizontal = uint64_t(editor->send(SCI_GETXOFFSET));
    editor->send(SCI_SETWRAPMODE, enabled ? SC_WRAP_CHAR : SC_WRAP_NONE);
    editor->send(SCI_SETHSCROLLBAR, !enabled);
    editor->send(SCI_SETWRAPVISUALFLAGS, enabled ? SC_WRAPVISUALFLAG_END : SC_WRAPVISUALFLAG_NONE);
    scrollEditorViewport(editor, top, horizontal);
}
}
