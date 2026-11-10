#ifndef UNIEDIT_BIG_FILE_VIEW_H
#define UNIEDIT_BIG_FILE_VIEW_H
#include "editor_styling.h"
#include "scintilla_view.h"
#include <QAbstractScrollArea>
#include <QByteArray>
#include <QTimer>
#include <QPoint>
#include <vector>

namespace uniedit {
/** BigFileView рисует только bounded readonly страницу байтов проекции UTF-8, в том
 * числе недопустимых: их и управляющие символы показывает byte_display блоками, а
 * границы единиц следуют правилам Go. Raw provenance и глобальные координаты
 * принадлежат Go. Старый кадр живёт до полного Finish. */
class BigFileView final : public QAbstractScrollArea {
  public:
/** @param sink Bounded очередь действий/selection; UE_OK принимает owned payload. */
    explicit BigFileView(NativeEventSink sink);
    /** Готовит отдельный draft; текущий текст и прокрутка остаются видимыми. */
    void beginPage();
    /** Возвращает число UTF-8 bytes draft для проверки полного Finish, без I/O. */
    uint64_t stagedLength() const { return draftBytes_; }
/** @param originalLine Исходный uint64 номер строки, 0 при неизвестном.
 * @param offset Точная длина уже принятого draft в UTF-8 bytes.
 * @param flags Биты продолжения before/after/unknown, только 0..7.
 * @param text Заимствованный непустой фрагмент до 64 КиБ, копируется.
 * @return UE_OK либо invalid/busy/resource; текущий опубликованный кадр не меняется. */
    ue_status appendFragment(uint64_t originalLine, uint64_t offset, uint64_t flags,
                             const QByteArray &text);
/** Атомарно публикует полностью принятый draft и обновляет прокрутку.
 * @return UE_OK либо UE_INVALID без Begin; старый кадр сохраняется до swap. */
    ue_status finishPage();
    /** Выделяет диапазон текущей страницы без изменения текста.
     * @param start Начальный UTF-8 byte offset, включая нулевой диапазон.
     * @param end Конечный UTF-8 byte offset; обе границы — границы единиц по правилам Go
     * (недопустимый байт — отдельная единица).
     * @return UE_OK либо UE_BUSY/UE_INVALID; ошибочный запрос сохраняет выделение. */
    ue_status setSelection(uint64_t start, uint64_t end);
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
    /** Прокручивает опубликованную страницу, не меняя глобального cursor.
     * @param offset Локальная UTF-8 граница в странице, включая EOF.
     * @param xOffset Горизонтальный pixel offset текущего фрагмента.
     * @return UE_OK либо invalid/busy/resource; текст и selection сохранены. */
    ue_status scroll(uint64_t offset, uint64_t xOffset);
    /** Возвращает pixel inset текста для display-only шкалы, без I/O. */
    int rulerInset() const { return gutterWidth(); }
/** @return Resident bytes текста/стилей/draft и консервативный overhead страницы. */
    uint64_t pageBytes() const;
/** @return Полная длина опубликованной страницы в UTF-8 bytes, не длина файла. */
    uint64_t textLength() const { return textBytes_; }
/** @return Наибольшая обработанная paint порция bytes текущего кадра для проверки bounded layout. */
    uint64_t maxPaintBytes() const { return maxPaintBytes_; }
/** @param index Локальный ordinal фрагмента. @return Исходный uint64 номер строки либо 0 вне массива. */
    uint64_t originalLine(size_t index) const;
/** @return Число resident фрагментов опубликованной страницы. */
    size_t fragmentCount() const { return fragments_.size(); }

  protected:
    /** Рисует bounded кадр. @param event Заимствованное Qt событие GUI-потока. */
    void paintEvent(QPaintEvent *event) override;
    /** Обновляет геометрию и scroll ranges. @param event Заимствованное Qt событие GUI-потока. */
    void resizeEvent(QResizeEvent *event) override;
    /** Передаёт клавишу в numeric действие Go. @param event Заимствованное Qt событие GUI-потока. */
    void keyPressEvent(QKeyEvent *event) override;
    /** Мышь адресует только текущий фрагмент; перевод в глобальный root делает Go. */
    void mousePressEvent(QMouseEvent *event) override;
    /** Обновляет только текущую drag позицию. @param event Заимствованное Qt событие GUI-потока. */
    void mouseMoveEvent(QMouseEvent *event) override;
    /** Завершает локальное выделение. @param event Заимствованное Qt событие GUI-потока. */
    void mouseReleaseEvent(QMouseEvent *event) override;
    /** Запрашивает закрытие через Go coordinator. @param event Заимствованное Qt событие GUI-потока. */
    void closeEvent(QCloseEvent *event) override;

  private:
/** Fragment владеет text/roles одного фрагмента; line/flags сохраняют только исходный номер/продолжение. */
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
/** fragments_ владеет текущим видимым кадром до атомарного Finish новой страницы. */
    std::vector<Fragment> fragments_;
    /** draft_ и draftBytes_ принадлежат только следующей ограниченной странице. */
    std::vector<Fragment> draft_;
    uint64_t draftBytes_ = 0;
/** sink_ доставляет действия; textBytes_/maxPaintBytes_ учитывают текущую страницу/paint без raw текста файла. */
    NativeEventSink sink_;
    uint64_t textBytes_ = 0, maxPaintBytes_ = 0;
    /** selection* адресуют только опубликованную ограниченную страницу. */
    uint64_t selectionStart_ = 0, selectionEnd_ = 0;
    bool selected_ = false;
/** loading_ разрешает draft append; текущая страница остаётся видимой. */
    bool loading_ = false;
    /** selectionTimer_ коалесцирует drag; pendingSelection_ относится к одному кадру. */
    QTimer selectionTimer_;
    uint64_t pendingSelection_ = 0, pendingKind_ = UE_ACTION_SELECT_POSITION;
    bool selecting_ = false;
    /** Возвращает фиксированную ширину поля исходных uint64 номеров в pixels. */
    int gutterWidth() const;
    /** Локальная UTF-8 позиция под мышью, без чтения/изменения текста. */
    uint64_t hitPosition(const QPoint &point) const;
    /** Доставляет последний mouse/Shift offset; UE_BUSY удерживает один retry. */
    void sendSelection() noexcept;
/** lineHeight возвращает положительную высоту локальной строки в pixels. */
    int lineHeight() const;
/** updateScroll пересчитывает только локальные Qt scroll ranges bounded страницы. */
    void updateScroll();
/** action отправляет numeric действие Go без самостоятельного открытия/изменения файла. */
    void action(uint64_t kind) noexcept;
};

struct BrowseDocument {
    ue_handle handle = 0;
    uint64_t documentID = 0, references = 1;
    WindowMapBinding binding, staged;
    bool loading = false;
    /** replacing/retained/hidden связывают отдельную проекцию с исходным видом. */
    ue_handle replacing = 0, retained = 0;
    bool hidden = false;
    QPointer<BigFileView> widget;
};
} // namespace uniedit
#endif
