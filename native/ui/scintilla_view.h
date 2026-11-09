#ifndef UNIEDIT_SCINTILLA_VIEW_H
#define UNIEDIT_SCINTILLA_VIEW_H

#include "bridge.h"
#include <QByteArray>
#include <QPointer>
#include <QThread>
#include <functional>
#include <memory>
#include <unordered_map>

class ScintillaEditBase;
namespace uniedit {
struct BrowseDocument;
class MainWindow;
class ClipboardTransfer;
using NativeEventSink = std::function<ue_status(ue_event)>;
struct NativeEventChannel {
    NativeEventSink sendEvent;
    std::function<ue_status(size_t)> reserve;
    NativeEventSink publishReserved;
    std::function<void(size_t)> release;
    /** editAvailable/tryAcquireEdit/releaseEdit ограничивают приложение одним proposal. */
    std::function<bool()> editAvailable, tryAcquireEdit;
    std::function<void()> releaseEdit;
};
ue_handle newHandle() noexcept;

// Сами immutable segments и перевод UTF-8 -> raw принадлежат Go Viewport.
// Native хранит привязку к той же карте, а не объявляет offset адресом файла.
struct WindowMapBinding {
    uint64_t root = 0, revision = 0, generation = 0, length = 0;
};
struct NativeDocument {
    ue_handle handle = 0;
    uint64_t documentID = 0, projectedRevision = 0, windowGeneration = 0;
    ue_projection mode = UE_FULL;
    WindowMapBinding windowMap;
    uint64_t pendingSeq = 0, lastNativeSeq = 0, references = 1;
    QPointer<ScintillaEditBase> editor;
    /** draftEditor скрыт и принадлежит editor; текущая Document не меняется до Finish. */
    QPointer<ScintillaEditBase> draftEditor;
    bool loading = false, programmatic = false, failedProjection = false, inputEnabled = false,
         provisionalEdit = false;
    WindowMapBinding staged;
    ue_projection stagedMode = UE_FULL;
    /** replacing — прежний вид, остающийся видимым до атомарного swap. */
    ue_handle replacing = 0;
    /** selectionSerial меняется только от пользовательской навигации/мыши. */
    uint64_t selectionSerial = 0;
    uint64_t loaded = 0;
    uint8_t utf8Remaining = 0, utf8Low = 0x80, utf8High = 0xbf;
};

class NativeController final {
  public:
    explicit NativeController(NativeEventChannel channel);
    ~NativeController();
    ue_status execute(const ue_request &request, const QByteArray &payload, ue_event &reply);
    bool empty() const;
    ue_status attachShell(MainWindow *shell);
    ue_status syncShell(ue_handle handle);
    void activateTab(ue_handle handle);

  private:
    QPointer<MainWindow> shell_;
    QThread *thread_;
    ue_status updateTab(const ue_request &request, const QByteArray &payload);

    NativeEventChannel channel_;
    /** clipboard_ владеет максимум одним draft после разрешения Go. */
    std::unique_ptr<ClipboardTransfer> clipboard_;
    /** editBusy_ удерживается producer до подтверждения/восстановления проекции Go. */
    bool editBusy_ = false;
    std::unordered_map<ue_handle, std::unique_ptr<NativeDocument>> views_;
    std::unordered_map<ue_handle, std::unique_ptr<BrowseDocument>> browse_;
    ue_status create(const ue_request &request, ue_event &reply);
    ue_status createBrowse(const ue_request &request, ue_event &reply);
    ue_status executeBrowse(const ue_request &request, const QByteArray &payload, ue_event &reply);
};
} // namespace uniedit
#endif
