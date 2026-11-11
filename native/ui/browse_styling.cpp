// Общие семантические роли SourceRoot: bounded byte arrays текущего окна.
#include "big_file_view.h"
#include "ScintillaEditBase.h"
#include <algorithm>
#include <cstring>
namespace uniedit {
namespace {
/** pageBudget ограничивает только native окно и его производные роли. */
constexpr uint64_t pageBudget = 4 * 1024 * 1024;
}
ue_status BigFileView::applyPalette(const StylePalette &palette) {
    palette_ = palette;
    themeReady_ = true;
    for (auto &fragment : fragments_)
        fragment.roles.clear();
    styleBytes_ = 0;
    if (wrap_) applyEditorPalette(wrapEditor_, palette_);
    viewport()->update();
    return UE_OK;
}
ue_status BigFileView::applyRoles(uint64_t offset, const QByteArray &roles) {
    if (loading_ || !themeReady_ || offset > textBytes_ ||
        uint64_t(roles.size()) > textBytes_ - offset)
        return UE_INVALID;
    for (const unsigned char role : roles)
        if (role > 12)
            return UE_INVALID;
    uint64_t start = 0, needed = 0;
    for (const auto &fragment : fragments_) {
        const auto end = start + uint64_t(fragment.text.size());
        if (offset < end && offset + uint64_t(roles.size()) > start && fragment.roles.isEmpty())
            needed += fragment.text.size();
        start = end;
    }
    if (needed > pageBudget - fragmentPageBytes())
        return UE_RESOURCE;
    start = 0;
    for (auto &fragment : fragments_) {
        const auto end = start + uint64_t(fragment.text.size());
        const auto lo = std::max(start, offset),
                   hi = std::min(end, offset + uint64_t(roles.size()));
        if (lo < hi) {
            if (fragment.roles.isEmpty()) {
                fragment.roles = QByteArray(fragment.text.size(), char(0));
                styleBytes_ += fragment.roles.size();
            }
            std::memcpy(fragment.roles.data() + lo - start, roles.constData() + lo - offset,
                        size_t(hi - lo));
        }
        start = end;
    }
    viewport()->update();
    if (wrap_) return applyEditorRoles(wrapEditor_, offset, roles, textBytes_);
    return UE_OK;
}
uint8_t BigFileView::roleAt(uint64_t offset) const {
    for (const auto &fragment : fragments_) {
        if (offset < uint64_t(fragment.text.size()))
            return fragment.roles.isEmpty() ? 0 : uint8_t(fragment.roles[qsizetype(offset)]);
        offset -= uint64_t(fragment.text.size());
    }
    return 0;
}


} // namespace uniedit
