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
HEADERS += $$PWD/byte_display.h
SOURCES += $$PWD/byte_display.cpp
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
HEADERS += $$PWD/results_model.h $$PWD/results_panel.h
SOURCES += $$PWD/results_model.cpp $$PWD/results_panel.cpp
HEADERS += $$PWD/search_dialog.h
SOURCES += $$PWD/search_dialog.cpp
HEADERS += $$PWD/search_transfer.h
SOURCES += $$PWD/search_transfer.cpp

HEADERS += $$PWD/browse_navigation.h
SOURCES += $$PWD/browse_navigation.cpp

HEADERS += $$PWD/browse_toolbar.h
SOURCES += $$PWD/browse_toolbar.cpp

SOURCES += $$PWD/browse_styling.cpp

SOURCES += $$PWD/filter_projection.cpp

SOURCES += $$PWD/filter_panel.cpp

HEADERS += $$PWD/column_ruler.h
SOURCES += $$PWD/column_ruler.cpp

HEADERS += $$PWD/command_bar.h
SOURCES += $$PWD/command_bar.cpp

SOURCES += $$PWD/json_actions.cpp

SOURCES += $$PWD/xml_actions.cpp

HEADERS += $$PWD/line_command_gutter.h
SOURCES += $$PWD/line_command_gutter.cpp

SOURCES += $$PWD/line_gutter_frame.cpp

HEADERS += $$PWD/profile_settings.h
SOURCES += $$PWD/profile_settings.cpp
SOURCES += $$PWD/display_settings.cpp

HEADERS += $$PWD/result_options.h
SOURCES += $$PWD/result_options.cpp

HEADERS += $$PWD/structure_model.h
SOURCES += $$PWD/structure_model.cpp

HEADERS += $$PWD/terminal_theme.h
SOURCES += $$PWD/terminal_theme.cpp
RESOURCES += $$PWD/terminal_resources.qrc

HEADERS += $$PWD/ispf_panel.h
SOURCES += $$PWD/ispf_panel.cpp

HEADERS += $$PWD/file_panel.h
SOURCES += $$PWD/file_panel.cpp

HEADERS += $$PWD/help.h
SOURCES += $$PWD/help.cpp

HEADERS += $$PWD/panel_memory.h
SOURCES += $$PWD/panel_memory.cpp

HEADERS += $$PWD/view_layout.h
SOURCES += $$PWD/view_layout.cpp
SOURCES += $$PWD/browse_wrapping.cpp
SOURCES += $$PWD/wrap_view.cpp
