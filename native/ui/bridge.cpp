#include "application.h"
#include "terminal_theme.h"
#include "bridge_internal.h"
#include "main_window.h"
#include "scintilla_view.h"
#include "actions.h"

#include <QApplication>
#include <QByteArray>
#include <QCoreApplication>
#include <QMetaObject>
#include <QObject>
#include <QPointer>
#include <QScopeGuard>
#include <QThread>
#include <QWidget>
#include <algorithm>
#include <atomic>
#include <cstring>
#include <deque>
#include <limits>
#include <memory>
#include <mutex>
#include <unordered_map>
#if defined(__APPLE__)
#include <pthread.h>
#endif

namespace {
/** payloadSlots/payloadBudget ограничивают одновременно owned C++ payload, не размер документа. */
constexpr size_t payloadSlots = 16;
constexpr uint64_t payloadBudget = uint64_t(payloadSlots) * UE_MAX_PAYLOAD_BYTES;
/** nextHandle выделяет монотонные IDs без повторного использования после освобождения. */
std::atomic<uint64_t> nextHandle{1};
/** allocateHandle использует CAS и возвращает ноль при исчерпании ID, не переполняя счётчик. */
ue_handle allocateHandle() noexcept {
    auto value = nextHandle.load();
    while (value != std::numeric_limits<uint64_t>::max()) {
        if (nextHandle.compare_exchange_weak(value, value + 1))
            return value;
    }
    return 0;
}
/** payloadMutex защищает payloads и payloadBytes между Go вызовами и GUI dispatch. */
std::mutex payloadMutex;
/** payloads владеет только C++ копиями bytes по непрозрачным handles. */
std::unordered_map<ue_handle, QByteArray> payloads;
/** payloadBytes считает resident объём payloads под payloadMutex. */
uint64_t payloadBytes = 0;

/** ApplicationRecord владеет приложением/оболочкой/controller и bounded очередью.
 * Qt pointers, argv и thread живут до drain; disposed/quitPending/running
 * сериализуют lifecycle, pending/sequence/fault учитывают ACK и первый отказ. */
struct ApplicationRecord {
    // QObject принадлежит Qt parent; QPointer защищает и внешнее уничтожение.
    int argc = 1;
    char name[8] = "uniedit";
    char *argv[2] = {name, nullptr};
    QPointer<QApplication> application;
    QPointer<QObject> dispatcher;
    QPointer<QWidget> shell;
    bool ownsApplication = false;
/** Освобождает shell/controller и owned event payloads до собственного QApplication. */
    ~ApplicationRecord() {
        delete shell.data();
        controller.reset();
        for (const auto &event : events)
            if (event.payload_handle)
                ue_payload_free(event.payload_handle);
        events.clear();
        if (ownsApplication && application)
            delete application.data();
    }
    QThread *thread = nullptr;
    std::unique_ptr<uniedit::NativeController> controller;
    /** Отдельный clipboard transfer результатов, не зависящий от редактора/вкладки. */
    uniedit::ClipboardTransfer resultClipboard;
    std::atomic<bool> disposed{false};
    std::atomic<bool> quitPending{false};
    std::atomic<bool> running{false};
    std::mutex eventMutex;
    std::deque<ue_event> events;
    size_t pending = 0;
    uint64_t sequence = 0;
    ue_status fault = UE_OK;
};
/** applicationMutex защищает registry живых application handles между потоками. */
std::mutex applicationMutex;
/** applications удерживает record до окончания dispatch; shared ownership не передаёт Qt между потоками. */
std::unordered_map<ue_handle, std::shared_ptr<ApplicationRecord>> applications;

/** findApplication проверяет handle и живые Qt application/dispatcher под mutex. */
std::shared_ptr<ApplicationRecord> findApplication(ue_handle handle) {
    std::lock_guard<std::mutex> lock(applicationMutex);
    const auto found = applications.find(handle);
    return found == applications.end() || !found->second->application || !found->second->dispatcher
               ? nullptr
               : found->second;
}

/** snapshotPayload заимствует implicit-shared C++ bytes под mutex; Go pointers не сохраняются. */
ue_status snapshotPayload(ue_handle handle, QByteArray &out) {
    if (!handle)
        return UE_OK;
    std::lock_guard<std::mutex> lock(payloadMutex);
    const auto found = payloads.find(handle);
    if (found == payloads.end())
        return UE_STALE_HANDLE;
    // QByteArray владеет C++ памятью; implicit sharing не сохраняет Go pointers.
    out = found->second;
    return UE_OK;
}

/** enqueueEvent ограничивает общую очередь/резервы и присваивает монотонную event sequence. */
ue_status enqueueEvent(const std::shared_ptr<ApplicationRecord> &record, ue_event event) {
    std::lock_guard<std::mutex> lock(record->eventMutex);
    if (record->disposed.load())
        return UE_STALE_HANDLE;
    if (record->pending + record->events.size() >= UE_QUEUE_CAPACITY)
        return UE_BUSY;
    if (record->sequence == std::numeric_limits<uint64_t>::max())
        return UE_RESOURCE;
    event.size = sizeof(event);
    event.major = UE_ABI_MAJOR;
    event.sequence = ++record->sequence;
    record->events.push_back(event);
    return UE_OK;
}

/** execute на GUI-потоке выполняет закрытую команду и публикует ровно один ACK с её исходом. */
void execute(const std::shared_ptr<ApplicationRecord> &record, const ue_request &request,
             const QByteArray &payload) noexcept {
    ue_event event{};
    event.kind = UE_EVENT_ACK;
    event.request_id = request.request_id;
    event.view_handle = request.view_handle;
    event.document_id = request.document_id;
    event.revision = request.expected_revision;
    event.window_generation = request.window_generation;
    event.status = uniedit::guarded([&]() -> ue_status {
        if (record->disposed.load())
            return UE_STALE_HANDLE;
        if (QThread::currentThread() != record->thread)
            return UE_WRONG_THREAD;
        if (request.kind == UE_CMD_BARRIER) {
            event.arg0 = uint64_t(payload.size());
            return UE_OK;
        }
        if (request.kind == UE_CMD_UPDATE_RESULT) {
            if (request.view_handle || request.document_id || request.expected_revision ||
                request.window_generation || request.arg1 || !record->shell)
                return UE_INVALID;
            auto *window = static_cast<uniedit::MainWindow *>(record->shell.data());
            return window->updateResult(request.arg0, payload);
        }
        if (request.kind == UE_CMD_GLOBAL_ACTIONS || request.kind == UE_CMD_OPEN_DIALOG ||
            request.kind == UE_CMD_NOTICE || request.kind == UE_CMD_OPEN_PATH_DONE ||
            request.kind == UE_CMD_CANCEL_OPEN || request.kind == UE_CMD_ACTIVATE_WINDOW) {
            if (request.view_handle || request.document_id || request.expected_revision ||
                request.window_generation || request.arg1 || !record->shell)
                return UE_INVALID;
            auto *window = static_cast<uniedit::MainWindow *>(record->shell.data());
            if (request.kind == UE_CMD_ACTIVATE_WINDOW) {
                if (request.arg0 || !payload.isEmpty()) return UE_INVALID;
                if (window->isMinimized()) window->showNormal();
                window->raise();
                window->activateWindow();
                return UE_OK;
            }
            if (request.kind == UE_CMD_CANCEL_OPEN)
                return request.arg0 ? UE_INVALID : window->cancelOpen();
            if (request.kind == UE_CMD_OPEN_PATH_DONE)
                return window->openPathDone(request.arg0);
            if (request.kind == UE_CMD_OPEN_DIALOG)
                return request.arg0 ? UE_INVALID : window->openDialog();
            if (request.kind == UE_CMD_NOTICE)
                return request.arg0 ? UE_INVALID : window->notice(payload);
            return window->globalActions(request.arg0);
        }
        if (request.kind == UE_CMD_DIALOG || request.kind == UE_CMD_CANCEL_DIALOG) {
            if (!record->shell)
                return UE_INVALID;
            auto *window = static_cast<uniedit::MainWindow *>(record->shell.data());
            if (request.kind == UE_CMD_CANCEL_DIALOG) {
                window->cancelDialog();
                return UE_OK;
            }
            return window->dialog(request, payload);
        }
        if(request.kind==UE_CMD_STRUCTURE_PAGE||request.kind==UE_CMD_STRUCTURE_CLEAR){
            if(!record->shell||request.view_handle||request.document_id||request.expected_revision||request.window_generation||request.arg0||request.arg1||request.flags)return UE_INVALID;
            return static_cast<uniedit::MainWindow *>(record->shell.data())->structure(request.kind,payload);
        }
        if (request.kind==UE_CMD_PROFILE) {
            return record->shell?static_cast<uniedit::MainWindow *>(record->shell.data())->profile(request,payload,&event):UE_BUSY;
        }
        if (request.kind == UE_CMD_WRAP) {
            if (!payload.isEmpty()) return UE_INVALID;
            return record->shell ? static_cast<uniedit::MainWindow *>(record->shell.data())->wrapView(request) : UE_BUSY;
        }
        if (request.kind>=UE_CMD_LINE_TOGGLE && request.kind<=UE_CMD_LINE_CLEAR) {
            return record->shell?static_cast<uniedit::MainWindow *>(record->shell.data())->lineCommands(request,payload,event):UE_BUSY;
        }
        if (request.kind >= UE_CMD_COMMAND_TOGGLE && request.kind <= UE_CMD_COMMAND_CLEAR) {
            return record->shell ? static_cast<uniedit::MainWindow *>(record->shell.data())->command(request,payload,event) : UE_BUSY;
        }
        if (request.kind == UE_CMD_COLUMNS) {
            return record->shell ? static_cast<uniedit::MainWindow *>(record->shell.data())->columns(request) : UE_BUSY;
        }
        if (request.kind == UE_CMD_RESULT_CONTEXT || request.kind == UE_CMD_RESULTS_STATE || request.kind == UE_CMD_RESULTS_PAGE || request.kind == UE_CMD_RESULTS_CLOSE) {
            if (request.view_handle || request.document_id || request.expected_revision ||
                request.window_generation || !record->shell) return UE_INVALID;
            return static_cast<uniedit::MainWindow *>(record->shell.data())->results(request.kind, request.arg0, request.arg1, payload);
        }
        if (request.kind >= UE_CMD_SEARCH_DIALOG && request.kind <= UE_CMD_REPLACEMENT_READ) {
            if (!record->shell) return UE_INVALID;
            return static_cast<uniedit::MainWindow *>(record->shell.data())->searchQuery(request, payload, event);
        }
        if (request.kind >= UE_CMD_CLIPBOARD_BEGIN && request.kind <= UE_CMD_CLIPBOARD_ABORT && !request.view_handle) {
            if (request.document_id || request.expected_revision || request.window_generation) return UE_INVALID;
            return record->resultClipboard.execute(request, payload);
        }
        const auto result = record->controller->execute(request, payload, event);
        if (result == UE_OK) {
            const auto synced = record->controller->syncShell(event.view_handle);
            if (synced != UE_OK)
                return synced;
            if (request.kind == UE_CMD_SHOW_VIEW) {
                if (request.arg1) return UE_INVALID;
                if (request.arg0 && record->shell) {
                    const auto moved = static_cast<uniedit::MainWindow *>(record->shell.data())->moveViewBefore(event.view_handle, request.arg0);
                    if (moved != UE_OK) return moved;
                }
                record->controller->activateTab(event.view_handle);
            }
        }
        return result;
    });
    const auto published = uniedit::guarded([&]() -> ue_status {
        std::lock_guard<std::mutex> lock(record->eventMutex);
        if (record->pending)
            --record->pending;
        if (record->disposed.load())
            return UE_STALE_HANDLE;
        if (record->events.size() >= UE_QUEUE_CAPACITY ||
            record->sequence == std::numeric_limits<uint64_t>::max())
            return UE_RESOURCE;
        event.size = sizeof(event);
        event.major = UE_ABI_MAJOR;
        event.sequence = ++record->sequence;
        record->events.push_back(event);
        return UE_OK;
    });
    if (published != UE_OK) {
        std::lock_guard<std::mutex> lock(record->eventMutex);
        record->fault = published;
    }
}
} // namespace

ue_handle uniedit::newHandle() noexcept { return allocateHandle(); }

extern "C" ue_status ue_query_abi(ue_abi_info *info) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        if (!info || info->size != sizeof(*info))
            return UE_INVALID;
        *info = {sizeof(*info),    UE_ABI_MAJOR,      UE_ABI_MINOR,         sizeof(ue_request),
                 sizeof(ue_event), sizeof(ue_handle), UE_MAX_PAYLOAD_BYTES, UE_QUEUE_CAPACITY};
        return UE_OK;
    });
}

extern "C" ue_status ue_payload_create(const uint8_t *bytes, uint64_t length,
                                       ue_handle *out) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        if (!out)
            return UE_INVALID;
        *out = 0;
        if (length > UE_MAX_PAYLOAD_BYTES || (!bytes && length))
            return UE_INVALID;
        std::lock_guard<std::mutex> lock(payloadMutex);
        if (payloads.size() >= payloadSlots || length > payloadBudget - payloadBytes)
            return UE_BUSY;
        const auto handle = allocateHandle();
        if (!handle)
            return UE_RESOURCE;
        QByteArray owned(reinterpret_cast<const char *>(bytes), qsizetype(length));
        payloads.emplace(handle, std::move(owned));
        payloadBytes += length;
        *out = handle;
        return UE_OK;
    });
}

extern "C" ue_status ue_payload_read(ue_handle handle, uint64_t offset, uint8_t *out,
                                     uint64_t capacity, uint64_t *written) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        if (!written)
            return UE_INVALID;
        *written = 0;
        if ((!out && capacity) || capacity > UE_MAX_PAYLOAD_BYTES)
            return UE_INVALID;
        std::lock_guard<std::mutex> lock(payloadMutex);
        const auto found = payloads.find(handle);
        if (found == payloads.end())
            return UE_STALE_HANDLE;
        const auto length = uint64_t(found->second.size());
        if (offset > length)
            return UE_INVALID;
        const auto size = std::min(capacity, length - offset);
        if (size)
            std::memcpy(out, found->second.constData() + offset, size_t(size));
        *written = size;
        return UE_OK;
    });
}

extern "C" ue_status ue_payload_free(ue_handle handle) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        std::lock_guard<std::mutex> lock(payloadMutex);
        const auto found = payloads.find(handle);
        if (found == payloads.end())
            return UE_STALE_HANDLE;
        payloadBytes -= uint64_t(found->second.size());
        payloads.erase(found);
        return UE_OK;
    });
}

extern "C" ue_status ue_app_create(uint32_t major, ue_handle *out) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        if (!out)
            return UE_INVALID;
        *out = 0;
        if (major != UE_ABI_MAJOR)
            return UE_ABI_MISMATCH;
        std::lock_guard<std::mutex> lock(applicationMutex);
        for (auto it = applications.begin(); it != applications.end();) {
            if (!it->second->application)
                it = applications.erase(it);
            else
                ++it;
        }
        if (!applications.empty())
            return UE_BUSY;
        auto record = std::make_shared<ApplicationRecord>();
        auto *instance = QCoreApplication::instance();
        if (instance) {
            if (QThread::currentThread() != instance->thread())
                return UE_WRONG_THREAD;
            if (!qobject_cast<QApplication *>(instance))
                return UE_INVALID;
        } else {
#if defined(__APPLE__)
            if (!pthread_main_np())
                return UE_WRONG_THREAD;
#endif
            record->application = uniedit::createApplication(record->argc, record->argv);
            record->ownsApplication = true;
            instance = record->application.data();
        }
        record->application = qobject_cast<QApplication *>(instance);
        uniedit::applyTerminalTheme(*record->application);
        record->thread = instance->thread();
        record->dispatcher = new QObject(instance);
        const std::weak_ptr<ApplicationRecord> weak = record;
        uniedit::NativeEventChannel channel;
        channel.sendEvent = [weak](ue_event event) -> ue_status {
            const auto owner = weak.lock();
            if (!owner)
                return UE_STALE_HANDLE;
            return enqueueEvent(owner, event);
        };
        channel.reserve = [weak](size_t count) -> ue_status {
            const auto owner = weak.lock();
            if (!owner)
                return UE_STALE_HANDLE;
            std::lock_guard<std::mutex> lock(owner->eventMutex);
            if (owner->disposed.load())
                return UE_STALE_HANDLE;
            if (owner->fault != UE_OK)
                return owner->fault;
            if (count > UE_QUEUE_CAPACITY - owner->pending - owner->events.size())
                return UE_BUSY;
            owner->pending += count;
            return UE_OK;
        };
        channel.publishReserved = [weak](ue_event event) -> ue_status {
            return uniedit::guarded([&]() -> ue_status {
                const auto owner = weak.lock();
                if (!owner)
                    return UE_STALE_HANDLE;
                std::lock_guard<std::mutex> lock(owner->eventMutex);
                if (!owner->pending)
                    return UE_INVALID;
                --owner->pending;
                if (owner->disposed.load())
                    return UE_STALE_HANDLE;
                if (owner->events.size() >= UE_QUEUE_CAPACITY ||
                    owner->sequence == std::numeric_limits<uint64_t>::max()) {
                    owner->fault = UE_RESOURCE;
                    return UE_RESOURCE;
                }
                event.size = sizeof(event);
                event.major = UE_ABI_MAJOR;
                event.sequence = ++owner->sequence;
                owner->events.push_back(event);
                return UE_OK;
            });
        };
        channel.release = [weak](size_t count) {
            if (const auto owner = weak.lock()) {
                std::lock_guard<std::mutex> lock(owner->eventMutex);
                if (count > owner->pending)
                    owner->fault = UE_INVALID;
                else
                    owner->pending -= count;
            }
        };
        record->controller = std::make_unique<uniedit::NativeController>(std::move(channel));
        const auto handle = allocateHandle();
        if (!handle)
            return UE_RESOURCE;
        applications.emplace(handle, record);
        *out = handle;
        return UE_OK;
    });
}

extern "C" ue_status ue_app_exec(ue_handle handle, int32_t *exitCode) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        if (!exitCode)
            return UE_INVALID;
        auto record = findApplication(handle);
        if (!record)
            return UE_STALE_HANDLE;
        if (QThread::currentThread() != record->thread)
            return UE_WRONG_THREAD;
        if (record->running.exchange(true))
            return UE_BUSY;
        const auto stopped = qScopeGuard([&] { record->running.store(false); });
        *exitCode = QApplication::exec();
        return uniedit::applicationResult(record->application.data());
    });
}

extern "C" ue_status ue_app_show(ue_handle handle) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        auto record = findApplication(handle);
        if (!record)
            return UE_STALE_HANDLE;
        if (QThread::currentThread() != record->thread)
            return UE_WRONG_THREAD;
        if (!record->shell) {
            const std::weak_ptr<ApplicationRecord> weak = record;
            record->shell = uniedit::createShell([weak](ue_event event) -> ue_status {
                const auto owner = weak.lock();
                if (!owner)
                    return UE_STALE_HANDLE;
                return enqueueEvent(owner, event);
            });
        }
        const auto attached = record->controller->attachShell(
            static_cast<uniedit::MainWindow *>(record->shell.data()));
        if (attached != UE_OK)
            return attached;
        record->shell->show();
        return UE_OK;
    });
}

extern "C" ue_status ue_app_quit(ue_handle handle) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        std::lock_guard<std::mutex> lock(applicationMutex);
        const auto found = applications.find(handle);
        if (found == applications.end())
            return UE_STALE_HANDLE;
        auto record = found->second;
        if (!record->application || !record->dispatcher)
            return UE_STALE_HANDLE;
        if (record->quitPending.exchange(true))
            return UE_OK;
        const bool queued = QMetaObject::invokeMethod(
            record->dispatcher.data(),
            [record] {
                if (!record->disposed.load())
                    QCoreApplication::exit(0);
                record->quitPending.store(false);
            },
            Qt::QueuedConnection);
        if (!queued) {
            record->quitPending.store(false);
            return UE_RESOURCE;
        }
        return UE_OK;
    });
}

extern "C" ue_status ue_app_dispose(ue_handle handle) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        std::shared_ptr<ApplicationRecord> record;
        {
            std::lock_guard<std::mutex> lock(applicationMutex);
            const auto found = applications.find(handle);
            if (found == applications.end())
                return UE_STALE_HANDLE;
            record = found->second;
            if (QThread::currentThread() != record->thread)
                return UE_WRONG_THREAD;
            std::lock_guard<std::mutex> events(record->eventMutex);
            if (record->running.load() || record->pending || !record->controller->empty())
                return UE_BUSY;
            record->disposed.store(true);
            for (const auto &event : record->events)
                if (event.payload_handle)
                    ue_payload_free(event.payload_handle);
            record->events.clear();
            applications.erase(found);
        }
        // QWidget/QObject и QApplication уничтожаются здесь, на GUI-потоке,
        // даже если background poll пока удерживает shared transport record.
        record->controller.reset();
        delete record->shell.data();
        record->shell.clear();
        delete record->dispatcher.data();
        record->dispatcher.clear();
        if (record->ownsApplication && record->application)
            delete record->application.data();
        record->application.clear();
        record->ownsApplication = false;
        return UE_OK;
    });
}

extern "C" ue_status ue_submit(ue_handle handle, const ue_request *request) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        if (!request || request->size != sizeof(*request))
            return UE_INVALID;
        if (request->major != UE_ABI_MAJOR)
            return UE_ABI_MISMATCH;
        if (!request->request_id || request->kind < UE_CMD_BARRIER ||
            request->kind > UE_CMD_UPDATE_RESULT)
            return UE_INVALID;
        if (request->kind == UE_CMD_BARRIER && (request->flags || request->view_handle))
            return UE_INVALID;
        if (request->kind != UE_CMD_CREATE_EDITOR && request->kind != UE_CMD_BEGIN_PROJECTION && request->kind != UE_CMD_SET_SELECTION && request->kind != UE_CMD_NAVIGATION_STATE &&
            request->kind != UE_CMD_SEARCH_DIALOG && request->flags)
            return UE_INVALID;
        if (request->kind != UE_CMD_BARRIER && request->kind != UE_CMD_APPEND_PROJECTION &&
            request->kind != UE_CMD_APPEND_FRAGMENT && request->kind != UE_CMD_APPEND_FRAGMENTS &&
            request->kind != UE_CMD_FINISH_PROJECTION_STATE &&
            request->kind != UE_CMD_ACCEPT_EDIT && request->kind != UE_CMD_SET_TAB_STATE &&
            request->kind != UE_CMD_NOTICE && request->kind != UE_CMD_UPDATE_RESULT && request->kind != UE_CMD_CLIPBOARD_CHUNK &&
            request->kind != UE_CMD_DIALOG && request->kind != UE_CMD_STYLE_PALETTE &&
            request->kind != UE_CMD_STYLE_ROLES && request->kind != UE_CMD_STYLE_FOLDS &&
            request->kind != UE_CMD_STRUCTURE_PAGE && request->kind != UE_CMD_RESULT_CONTEXT && request->kind != UE_CMD_PROFILE && request->kind != UE_CMD_LINE_RESOLVE && request->kind != UE_CMD_LINE_ROWS && request->kind != UE_CMD_COMMAND_RESOLVE && request->kind != UE_CMD_LINE_LABELS && request->kind != UE_CMD_RESULTS_STATE && request->kind != UE_CMD_RESULTS_PAGE &&
            request->kind != UE_CMD_SEARCH_RESOLVE && request->kind != UE_CMD_BROWSE_STATE && request->kind != UE_CMD_NAVIGATION_STATE &&
            request->kind != UE_CMD_SEARCH_DIALOG && request->payload_handle)
            return UE_INVALID;
        const ue_request copied = *request;
        QByteArray payload;
        const auto status = snapshotPayload(copied.payload_handle, payload);
        if (status != UE_OK)
            return status;
        std::lock_guard<std::mutex> lock(applicationMutex);
        const auto found = applications.find(handle);
        if (found == applications.end())
            return UE_STALE_HANDLE;
        auto record = found->second;
        if (!record->application || !record->dispatcher)
            return UE_STALE_HANDLE;
        {
            std::lock_guard<std::mutex> events(record->eventMutex);
            if (record->fault != UE_OK)
                return record->fault;
            if (record->pending + record->events.size() >= UE_QUEUE_CAPACITY)
                return UE_BUSY;
            ++record->pending;
        }
        bool queued = false;
        try {
            queued = QMetaObject::invokeMethod(
                record->dispatcher.data(),
                [record, copied, payload] { execute(record, copied, payload); },
                Qt::QueuedConnection);
        } catch (...) {
            std::lock_guard<std::mutex> events(record->eventMutex);
            --record->pending;
            throw;
        }
        if (!queued) {
            std::lock_guard<std::mutex> events(record->eventMutex);
            --record->pending;
            return UE_RESOURCE;
        }
        return UE_OK;
    });
}

extern "C" ue_status ue_poll_event(ue_handle handle, ue_event *event) noexcept {
    return uniedit::guarded([&]() -> ue_status {
        if (!event || event->size != sizeof(*event))
            return UE_INVALID;
        if (event->major != UE_ABI_MAJOR)
            return UE_ABI_MISMATCH;
        auto record = findApplication(handle);
        if (!record)
            return UE_STALE_HANDLE;
        std::lock_guard<std::mutex> lock(record->eventMutex);
        if (record->disposed.load())
            return UE_STALE_HANDLE;
        if (record->events.empty())
            return record->fault == UE_OK ? UE_EMPTY : record->fault;
        *event = record->events.front();
        record->events.pop_front();
        return UE_OK;
    });
}
