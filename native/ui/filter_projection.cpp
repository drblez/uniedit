#include "scintilla_view.h"
#include "big_file_view.h"
#include "main_window.h"
#include "ScintillaEditBase.h"

namespace uniedit {
// filterSwap удерживает ровно один исходный вид. Публикация draft уже завершена;
// при отказе replaceView владение и видимость обоих widgets остаются прежними.
ue_status NativeController::filterSwap(const ue_request &request) {
    if (request.flags || request.payload_handle || request.arg1 || !request.arg0 || request.arg0 == request.view_handle)
        return UE_INVALID;
    const auto currentEdit = views_.find(request.view_handle), oldEdit = views_.find(request.arg0);
    const auto currentBrowse = browse_.find(request.view_handle), oldBrowse = browse_.find(request.arg0);
    if ((currentEdit == views_.end() && currentBrowse == browse_.end()) ||
        (oldEdit == views_.end() && oldBrowse == browse_.end())) return UE_STALE_HANDLE;
    const bool restore = request.kind == UE_CMD_FILTER_RESTORE;
    auto ready = [](const auto &doc) { return !doc.loading && doc.references == 1; };
    if (currentEdit != views_.end() && (!ready(*currentEdit->second) || currentEdit->second->pendingSeq || (!restore && currentEdit->second->failedProjection))) return UE_BUSY;
    if (oldEdit != views_.end() && (!ready(*oldEdit->second) || oldEdit->second->pendingSeq)) return UE_BUSY;
    if (currentBrowse != browse_.end() && !ready(*currentBrowse->second)) return UE_BUSY;
    if (oldBrowse != browse_.end() && !ready(*oldBrowse->second)) return UE_BUSY;
    const auto documentID = currentEdit != views_.end() ? currentEdit->second->documentID : currentBrowse->second->documentID;
    const auto oldID = oldEdit != views_.end() ? oldEdit->second->documentID : oldBrowse->second->documentID;
    const auto revision = currentEdit != views_.end() ? currentEdit->second->projectedRevision : currentBrowse->second->binding.revision;
    const auto generation = currentEdit != views_.end() ? currentEdit->second->windowGeneration : currentBrowse->second->binding.generation;
    const bool oldHidden = oldEdit != views_.end() ? oldEdit->second->hidden : oldBrowse->second->hidden;
    auto &replacing = currentEdit != views_.end() ? currentEdit->second->replacing : currentBrowse->second->replacing;
    auto &retained = currentEdit != views_.end() ? currentEdit->second->retained : currentBrowse->second->retained;
    if (documentID != request.document_id || documentID != oldID || revision != request.expected_revision || generation != request.window_generation ||
        (restore ? (!oldHidden || retained != request.arg0) : (oldHidden || retained || replacing != request.arg0))) return UE_STALE_REVISION;
    QWidget *current = currentEdit != views_.end() ? static_cast<QWidget *>(currentEdit->second->editor.data()) : currentBrowse->second->widget.data();
    QWidget *old = oldEdit != views_.end() ? static_cast<QWidget *>(oldEdit->second->editor.data()) : oldBrowse->second->widget.data();
    if (!current || !old) return UE_STALE_HANDLE;
    if (shell_) {
        const auto targetRevision = restore ? (oldEdit != views_.end() ? oldEdit->second->projectedRevision : oldBrowse->second->binding.revision) : revision;
        const auto targetGeneration = restore ? (oldEdit != views_.end() ? oldEdit->second->windowGeneration : oldBrowse->second->binding.generation) : generation;
        const auto status = shell_->replaceView(restore ? request.view_handle : request.arg0,
            restore ? request.arg0 : request.view_handle, documentID, targetRevision, targetGeneration, restore ? old : current);
        if (status != UE_OK) return status;
    }
    if (restore) {
        // После ResolveEdit текущая проекция намеренно invalid. Она удаляется,
        // а удержанный буфер станет draft нового Go root; до Finish ввод закрыт.
        if (currentEdit != views_.end() && currentEdit->second->failedProjection && oldEdit != views_.end()) {
            oldEdit->second->inputEnabled = false;
            oldEdit->second->editor->send(SCI_SETREADONLY, true);
        }
        if (oldEdit != views_.end()) oldEdit->second->hidden = false;
        else oldBrowse->second->hidden = false;
        delete current;
        if (currentEdit != views_.end()) views_.erase(currentEdit);
        else browse_.erase(currentBrowse);
    } else {
        if (oldEdit != views_.end()) oldEdit->second->hidden = true;
        else oldBrowse->second->hidden = true;
        old->hide();
        retained = request.arg0;
        replacing = 0;
    }
    return UE_OK;
}
} // namespace uniedit
