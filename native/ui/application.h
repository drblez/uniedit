#ifndef UNIEDIT_APPLICATION_H
#define UNIEDIT_APPLICATION_H
#include "scintilla_view.h"
class QApplication;
class QWidget;
namespace uniedit {
/** Создаёт Qt application с защитой dispatch от исключений.
 * @param argc Сохраняемый живым счётчик argv; Qt вправе изменить его.
 * @param argv Сохраняемые живыми UTF-8 аргументы, владение остаётся caller.
 * @return Новый QApplication; caller удаляет его на главном GUI-потоке. */
QApplication *createApplication(int &argc, char **argv);
/** Создаёт оболочку вкладок без чтения файлов.
 * @param sink Очередь owned событий; UE_OK принимает payload.
 * @return Новый QWidget, которым владеет application record до удаления. */
QWidget *createShell(NativeEventSink sink);
/** Читает безопасный исход Qt dispatch.
 * @param application Заимствованный QApplication, допускается чужой экземпляр.
 * @return Первый UE_RESOURCE/UE_EXCEPTION либо UE_OK, без показа what(). */
ue_status applicationResult(QApplication *application) noexcept;
} // namespace uniedit
#endif
