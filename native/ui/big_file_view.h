#ifndef UNIEDIT_BIG_FILE_VIEW_H
#define UNIEDIT_BIG_FILE_VIEW_H
#include "editor_styling.h"
#include "scintilla_view.h"
#include <QAbstractScrollArea>
#include <QByteArray>
#include <vector>

namespace uniedit {
class BigFileView final : public QAbstractScrollArea {
  public:
    explicit BigFileView(NativeEventSink sink);
    /** Готовит отдельный draft; текущий текст и прокрутка остаются видимыми. */
    void beginPage();
    /** Возвращает число UTF-8 bytes draft для проверки полного Finish, без I/O. */
    uint64_t stagedLength() const { return draftBytes_; }
    ue_status appendFragment(uint64_t originalLine, uint64_t offset, uint64_t flags,
                             const QByteArray &text);
    ue_status finishPage();
    /** Устанавливает общую палитру и очищает прежние роли.
     * @param palette Проверенная палитра 13 ролей, копируется до возврата.
     * @return UE_OK; текст, offsets и история не меняются. */
    ue_status applyPalette(const StylePalette &palette);
    /**
     * Применяет owned копию roles к локальному byte offset готовой страницы.
     * @param offset Нулевая UTF-8 позиция в concatenation фрагментов.
     * @param roles Заимствованные роли 0..12; данные копируются до возврата.
     * @return UE_OK либо invalid/resource; текст и номера строк не меняются.
     */
    ue_status applyRoles(uint64_t offset, const QByteArray &roles);
    /** Возвращает роль UTF-8 byte offset либо 0 за пределами/без styles. */
    uint8_t roleAt(uint64_t offset) const;
    uint64_t pageBytes() const;
    uint64_t textLength() const { return textBytes_; }
    uint64_t maxPaintBytes() const { return maxPaintBytes_; }
    uint64_t originalLine(size_t index) const;
    size_t fragmentCount() const { return fragments_.size(); }

  protected:
    void paintEvent(QPaintEvent *event) override;
    void resizeEvent(QResizeEvent *event) override;
    void keyPressEvent(QKeyEvent *event) override;
    void closeEvent(QCloseEvent *event) override;

  private:
    struct Fragment {
        uint64_t line, flags;
        QByteArray text;
        /** roles — ограниченная owned копия byte ролей того же фрагмента. */
        QByteArray roles;
    };
    /** palette_/themeReady_ задают общий цвет, не запускают lexer. */
    StylePalette palette_;
    bool themeReady_ = false;
    /** styleBytes_ учитывает дополнительную память ролей в pageBudget. */
    uint64_t styleBytes_ = 0;
    std::vector<Fragment> fragments_;
    /** draft_ и draftBytes_ принадлежат только следующей ограниченной странице. */
    std::vector<Fragment> draft_;
    uint64_t draftBytes_ = 0;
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
