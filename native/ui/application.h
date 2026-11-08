#ifndef UNIEDIT_APPLICATION_H
#define UNIEDIT_APPLICATION_H
#include "scintilla_view.h"
class QApplication;
class QWidget;
namespace uniedit {
QApplication *createApplication(int &argc, char **argv);
QWidget *createShell(NativeEventSink sink);
ue_status applicationResult(QApplication *application) noexcept;
} // namespace uniedit
#endif
