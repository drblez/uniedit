QT += core gui widgets testlib core5compat
CONFIG += console testcase c++17
CONFIG -= app_bundle
DEFINES += EXPORT_IMPORT_API=
TEMPLATE = app
TARGET = uniedit-native-test

isEmpty(UNIEDIT_TEST_SOURCE): UNIEDIT_TEST_SOURCE = $$PWD/harness_test.cpp
SOURCES += $$UNIEDIT_TEST_SOURCE
INCLUDEPATH += $$PWD/../ui $$PWD/../lex $$PWD/../../third_party/scintilla/include $$PWD/../../third_party/scintilla/qt/ScintillaEditBase $$PWD/../../third_party/lexilla/include

!isEmpty(UNIEDIT_LIB_DIR) {
    # qmake не выводит зависимости make из -l: обновлённый архив требует relink.
    PRE_TARGETDEPS += $$files($$UNIEDIT_LIB_DIR/*.a)
    isEmpty(UNIEDIT_SANITIZER) {
        exists($$UNIEDIT_LIB_DIR/libuniedit_ui.a): LIBS += -L$$UNIEDIT_LIB_DIR -luniedit_ui -lScintillaEditBase
        exists($$UNIEDIT_LIB_DIR/libuniedit_lex.a): LIBS += -L$$UNIEDIT_LIB_DIR -luniedit_lex -llexilla
    } else {
        RESOURCES += $$PWD/../ui/terminal_resources.qrc
        # Наши native-исходники инструментируются, а не только сам test.cpp.
        SOURCES += $$files($$PWD/../ui/*.cpp) $$files($$PWD/../lex/*.cpp)
        HEADERS += $$files($$PWD/../ui/*.h) $$files($$PWD/../lex/*.h)
        exists($$UNIEDIT_LIB_DIR/libScintillaEditBase.a): LIBS += -L$$UNIEDIT_LIB_DIR -lScintillaEditBase
        exists($$UNIEDIT_LIB_DIR/liblexilla.a): LIBS += -L$$UNIEDIT_LIB_DIR -llexilla
    }
}

!isEmpty(UNIEDIT_SANITIZER) {
    QMAKE_CXXFLAGS += -fsanitize=$$UNIEDIT_SANITIZER -fno-omit-frame-pointer
    QMAKE_LFLAGS += -fsanitize=$$UNIEDIT_SANITIZER
}

INCLUDEPATH += $$PWD/../../third_party/scintilla/src
