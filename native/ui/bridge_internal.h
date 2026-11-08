#ifndef UNIEDIT_UI_BRIDGE_INTERNAL_H
#define UNIEDIT_UI_BRIDGE_INTERNAL_H

#include "bridge.h"
#include <new>
#include <utility>

namespace uniedit {
// Ни what(), ни произвольные сообщения исключений не попадают в C ABI/логи.
template <class Action> ue_status guarded(Action &&action) noexcept {
    try {
        return std::forward<Action>(action)();
    } catch (const std::bad_alloc &) {
        return UE_RESOURCE;
    } catch (...) {
        return UE_EXCEPTION;
    }
}
} // namespace uniedit
#endif
