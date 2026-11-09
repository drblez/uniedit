QT += core gui widgets core5compat
TEMPLATE = lib
TARGET = uniedit_ui
CONFIG += staticlib c++17
CONFIG -= shared lib_bundle
DEFINES += EXPORT_IMPORT_API=
HEADERS += $$PWD/bridge.h $$PWD/bridge_internal.h $$PWD/scintilla_view.h
SOURCES += $$PWD/bridge.cpp $$PWD/scintilla_view.cpp
HEADERS += $$PWD/edit_events.h
SOURCES += $$PWD/edit_events.cpp
HEADERS += $$PWD/big_file_view.h
SOURCES += $$PWD/big_file_view.cpp
HEADERS += $$PWD/application.h
SOURCES += $$PWD/application.cpp
INCLUDEPATH += $$PWD $$PWD/../../third_party/scintilla/include $$PWD/../../third_party/scintilla/qt/ScintillaEditBase

INCLUDEPATH += $$PWD/../../third_party/scintilla/src

HEADERS += $$PWD/main_window.h
SOURCES += $$PWD/main_window.cpp

HEADERS += $$PWD/file_dialog.h
SOURCES += $$PWD/file_dialog.cpp

HEADERS += $$PWD/actions.h
SOURCES += $$PWD/actions.cpp

HEADERS += $$PWD/dialogs.h
SOURCES += $$PWD/dialogs.cpp

HEADERS += $$PWD/editor_styling.h
SOURCES += $$PWD/editor_styling.cpp
