#include "main_window.h"
#include "big_file_view.h"
#include "ScintillaEditBase.h"
#include "view_layout.h"

namespace uniedit {
ue_status MainWindow::wrapView(const ue_request &request) {
    if (request.arg0 > 1 || request.arg1 || request.flags) return UE_INVALID;
    const auto found = views_.find(request.view_handle);
    if (found == views_.end()) return UE_STALE_HANDLE;
    auto &tab = found->second;
    if (tab.document != request.document_id || tab.revision != request.expected_revision ||
        tab.generation != request.window_generation) return UE_STALE_REVISION;
    const bool enabled = request.arg0 != 0;
    if (auto *editor = qobject_cast<ScintillaEditBase *>(tab.widget.data()))
        setEditorWrap(editor, enabled);
    else if (auto *browse = dynamic_cast<BigFileView *>(tab.widget.data())) {
        if(auto *editor=browse->wrappedEditor())tab.widget->setProperty("uniedit-zoom",int(editor->send(SCI_GETZOOM)));
        const auto status = browse->setWrapEnabled(enabled);
        if (status != UE_OK) return status;
        if(enabled && tab.widget->property("uniedit-zoom").isValid())
            browse->wrappedEditor()->send(SCI_SETZOOM,tab.widget->property("uniedit-zoom").toInt());
    } else return UE_INVALID;
    tab.wrap = enabled;
    refresh();
    return UE_OK;
}
}
