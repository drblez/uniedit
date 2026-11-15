#ifndef UNIEDIT_TERMINAL_THEME_H
#define UNIEDIT_TERMINAL_THEME_H
#include <QColor>
#include <QFont>
class QApplication;
class ScintillaEditBase;
namespace uniedit {
/** Общие цвета greenscreen: Background — экран, Surface — поля/панели,
 * Foreground — основной phosphor green, Bright — усиленный текст/selection,
 * Dim — вторичная информация, Border — рамки, CurrentLine — строка курсора,
 * Cyan/Blue — защищённые подписи/акценты, White — значения,
 * Yellow/Red — предупреждения/ошибки, Magenta — структурированный текст. */
namespace terminal {
inline constexpr QRgb Background = 0x000904, Surface = 0x06150a,
                      Foreground = 0x66ff66, Bright = 0xb4ffb4,
                      Dim = 0x4a9b58, Border = 0x245c32,
                      CurrentLine = 0x092312, Cyan = 0x78dce8, Blue = 0x849ee8,
                      White = 0xd4edda, Yellow = 0xffd966, Red = 0xff6b68,
                      Magenta = 0xb494e8;
}
/** Возвращает встроенный IBM 3270 Regular размером 12 pt с проверенной
 * собственной кириллицей. Вызывается на GUI-потоке при живом QApplication.
 * @return Значение QFont; недоступный ресурс/русские glyphs дают исключение,
 * которое ловит C ABI guarded. Системная установка/сеть не используются. */
QFont terminalFont();
/** Устанавливает единую Fusion/greenscreen палитру, шрифт и прямые поля.
 * @param application Живой QApplication того же GUI-потока, заимствован.
 * Повтор для того же приложения не меняет widgets/документы; lifetime font
 * принадлежит Qt application, состояние редактора не сохраняется здесь. */
void applyTerminalTheme(QApplication &application);
/** Настраивает пустую Scintilla-проекцию до загрузки текста/стилей.
 * @param editor Заимствованный GUI widget; требуются живой QApplication и
 * отсутствие опубликованной проекции. Задаёт font/background/selection/caret,
 * не создаёт text edit или Undo. nullptr даёт исключение guarded границе. */
void applyTerminalEditorStyle(ScintillaEditBase *editor);
/** Задаёт обозначения окончаний строк; SetDocPointer в Scintilla сбрасывает их. */
void configureEditorEndings(ScintillaEditBase *editor);
}
#endif
