#include "browse_navigation.h"
#include <QSignalBlocker>
#include <QVariant>
namespace uniedit {
BrowseNavigation::BrowseNavigation(QWidget *parent, std::function<ue_status(uint64_t)> seek)
    : QScrollBar(Qt::Vertical, parent), seek_(std::move(seek)) {
    setObjectName(QStringLiteral("global-document-scrollbar"));
    setRange(0, int(Scale));
    setPageStep(1000);
    hide();
    timer_.setSingleShot(true);
    timer_.setInterval(20);
    connect(this, &QScrollBar::valueChanged, this, [this](int value) {
        pending_ = uint64_t(value);
        timer_.start();
    });
    connect(&timer_, &QTimer::timeout, this, [this] {
        if (seek_(pending_) == UE_BUSY) timer_.start();
    });
}
void BrowseNavigation::metrics(ue_handle handle, uint64_t total, uint64_t position,
                               uint64_t normalized, bool shown) {
    if (handle_ != handle || !shown) timer_.stop();
    handle_ = handle;
    setProperty("raw-size", QVariant::fromValue<qulonglong>(total));
    setProperty("raw-position", QVariant::fromValue<qulonglong>(position));
    const QSignalBlocker blocker(this);
    // Подтверждение старого кадра не сдвигает ручку во время нового drag/retry.
    if (!isSliderDown() && !timer_.isActive()) setValue(int(normalized));
    setVisible(shown);
    setEnabled(total != 0);
}
} // namespace uniedit
