#ifndef UNIEDIT_BIG_FILE_VIEW_H
#define UNIEDIT_BIG_FILE_VIEW_H
#include "scintilla_view.h"
#include <QAbstractScrollArea>
#include <QByteArray>
#include <vector>

namespace uniedit {
class BigFileView final : public QAbstractScrollArea {
  public:
    explicit BigFileView(NativeEventSink sink);
    void beginPage();
    ue_status appendFragment(uint64_t originalLine, uint64_t offset, uint64_t flags, const QByteArray &text);
    ue_status finishPage();
    uint64_t pageBytes() const;
    uint64_t textLength() const {
        return textBytes_;
    }
    uint64_t maxPaintBytes() const {
        return maxPaintBytes_;
    }
    uint64_t originalLine(size_t index) const;
    size_t fragmentCount() const {
        return fragments_.size();
    }

  protected:
    void paintEvent(QPaintEvent *event) override;
    void resizeEvent(QResizeEvent *event) override;
    void keyPressEvent(QKeyEvent *event) override;
    void closeEvent(QCloseEvent *event) override;

  private:
    struct Fragment {
        uint64_t line, flags;
        QByteArray text;
    };
    std::vector<Fragment> fragments_;
    NativeEventSink sink_;
    uint64_t textBytes_ = 0, maxPaintBytes_ = 0;
    bool loading_ = false;
    int lineHeight() const;
    void updateScroll();
    void action(uint64_t kind) noexcept;
};

struct BrowseDocument {
    ue_handle handle = 0;
    uint64_t documentID = 0, references = 1;
    WindowMapBinding binding, staged;
    bool loading = false;
    QPointer<BigFileView> widget;
};
} // namespace uniedit
#endif
