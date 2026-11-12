#ifndef UNIEDIT_ISPF_PANEL_H
#define UNIEDIT_ISPF_PANEL_H
#include <QDialog>
#include <functional>
class QCheckBox;
class QGridLayout;
class QHBoxLayout;
class QKeyEvent;
class QLabel;
class QLineEdit;
class QPushButton;
class QVBoxLayout;
namespace uniedit {
/** Название физического сочетания выполнения многострочного ввода.
 * @return Cmd+Enter на macOS с обычным Qt mapping, иначе Ctrl+Enter;
 * учитывает AA_MacDontSwapCtrlAndMeta. Не меняет привязки клавиатуры. */
QString executeShortcutName();
/** Каркас панели ISPF: строка 1 — заголовок по центру и счётчик справа,
 * строка 2 — сообщение, далее тело в QScrollArea, внизу строка функциональных
 * клавиш. Оформление задаётся динамическим свойством ispf, селекторы которого
 * содержит stylesheet терминальной темы. Все виджеты принадлежат панели. */
class IspfPanel : public QDialog {
  public:
    /** @param parent Окно-владелец; @param title Заголовок панели и windowTitle.
     * Минимальная ширина — 80 колонок по QFontMetrics шрифта панели ('M'). */
    IspfPanel(QWidget *parent, const QString &title);
    /** Меняет строку 1 и windowTitle на одно и то же значение. */
    void setTitle(const QString &title);
    /** @param text Правый край строки 1, например «Строки 1-8 из 37». */
    void setCounter(const QString &text);
    /** Показывает строку 2.
     * @param text Простой текст сообщения; пустой очищает строку.
     * @param role Роль оформления: "error", "warning", "info" или nullptr. */
    void message(const QString &text, const char *role);
    /** @return Сетка тела панели; виджеты в неё добавляет вызывающий код. */
    QGridLayout *body() const;
    /** Добавляет строку тела «Метка . . . поле».
     * @param label Надпись дословно по макету, с точками-заполнителями.
     * @param name objectName поля.
     * @return Поле ввода; надпись — его buddy, accessibleName — надпись без точек. */
    QLineEdit *field(const QString &label, const char *name);
    /** Создаёт однобуквенный флажок по Р7: «/» — отмечен, «_» — не отмечен;
     * щелчок, пробел и ввод «/» переключают. В сетку тела не добавляется.
     * @param text Надпись справа от отметки; она же text() и accessibleName.
     * @param name objectName флажка. */
    QCheckBox *flag(const QString &text, const char *name);
    /** Добавляет в строку клавиш надпись «F3=Выход», нажимаемую мышью. Надпись,
     * с которой строка превысила бы 77 колонок, начинает следующую строку.
     * @param key Qt::Key_* с необязательными модификаторами: Enter/Return выполняется по Enter и Ctrl+Enter,
     * F4 открывает список QComboBox в фокусе, прочие — QShortcut окна панели.
     * @param label Название действия; @param name objectName кнопки.
     * @param action Действие клавиши; для F4 может быть пустым.
     * @param context Необязательный виджет, в пределах которого действует сочетание.
     * @return Кнопка клавиши; отключённая кнопка не выполняет действие. */
    QPushButton *key(int key, const QString &label, const char *name, std::function<void()> action, QWidget *context=nullptr);

  protected:
    /** Enter и Ctrl+Enter, не принятые виджетом в фокусе, выполняют клавишу
     * Enter; остальное, включая Esc → reject(), обрабатывает QDialog. */
    void keyPressEvent(QKeyEvent *event) override;

  private:
    QLabel *title_, *counter_, *message_;
    QGridLayout *body_;
    /** Строки функциональных клавиш; keys_ — последняя из них. */
    QVBoxLayout *keyRows_;
    QHBoxLayout *keys_ = nullptr;
    /** Колонки, занятые надписями последней строки клавиш вместе с промежутками. */
    int keyColumns_ = 0;
    /** Кнопка клавиши Enter; nullptr, пока клавиша не добавлена. */
    QPushButton *enter_ = nullptr;
    /** Кнопка клавиши F4; nullptr, пока клавиша не добавлена. */
    QPushButton *list_ = nullptr;
    /** Открывает список в фокусе либо первый видимый доступный список панели. */
    void showList();
};
} // namespace uniedit
#endif
