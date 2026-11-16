#include "terminal_theme.h"
#include "ScintillaEditBase.h"
#include <QApplication>
#include <QFontDatabase>
#include <QRawFont>
#include <QResource>
#include <QStyleFactory>
#include <QVariant>
#include <QThreadPool>
#include <QFontMetrics>
#include <QIcon>
#include <stdexcept>
#include <utility>

/** Явная ссылка удерживает qrc object в статическом архиве cgo. Макрос должен
 * находиться в глобальном namespace: иначе Qt resource symbol меняет mangling. */
static void initializeTerminalResources() {
    Q_INIT_RESOURCE(terminal_resources);
}
namespace uniedit {
namespace {
/** bgr переводит RGB палитру Qt в порядок цветов Scintilla без alpha. */
uint32_t bgr(QRgb rgb) {
    return ((rgb & 0xff) << 16) | (rgb & 0xff00) | ((rgb >> 16) & 0xff);
}
/** fontWarmup выполняет фоновую подстановку шрифта текущего QApplication. */
QThreadPool *fontWarmup = nullptr;
/** finishFontWarmup ждёт подстановку шрифта до разрушения QGuiApplication: задача
 * обращается к QFontDatabase, и после ~QGuiApplication Qt завершает процесс через
 * qFatal. Общий пул Qt ждёт свои задачи только в ~QCoreApplication, то есть позже;
 * при загруженном процессоре задача не успевала завершиться до закрытия приложения. */
void finishFontWarmup() {
    delete std::exchange(fontWarmup, nullptr);
}
/** terminalStyle задаёт прямоугольные поля без градиентов. Цвета semantic
 * подсветки приходят отдельно из Go; stylesheet не перекрывает текст Scintilla. */
const char terminalStyle[] = R"QSS(
QWidget { selection-background-color: #66ff66; selection-color: #000904; }
QMainWindow, QDialog, QMessageBox { background: #000904; }
QMenuBar, QToolBar, QStatusBar { background: #06150a; border: 0; }
QMenuBar { color: #78dce8; border-bottom: 1px solid #245c32; padding: 2px 4px; }
QMenuBar::item { padding: 5px 10px; background: transparent; }
QMenuBar::item:selected, QMenu::item:selected { background: #66ff66; color: #000904; }
QMenu { background: #06150a; border: 1px solid #4a9b58; padding: 4px; }
QMenu::item { padding: 5px 22px 5px 12px; }
QMenu::separator { height: 1px; background: #245c32; margin: 4px 8px; }
QToolBar { spacing: 4px; padding: 4px; border-bottom: 1px solid #245c32; }
QToolBar::separator { width: 1px; background: #245c32; margin: 3px 6px; }
QToolButton, QPushButton { background: #06150a; color: #66ff66; border: 1px solid #245c32; border-radius: 0; padding: 5px 10px; }
QToolButton:hover, QPushButton:hover { border-color: #66ff66; background: #092312; }
QToolButton:pressed, QToolButton:checked, QPushButton:pressed { background: #66ff66; color: #000904; }
QPushButton:default { border: 1px solid #b4ffb4; }
QPushButton:focus, QToolButton:focus { border: 1px solid #b4ffb4; }
QPushButton:disabled, QToolButton:disabled { color: #4a6b50; border-color: #17341e; }
QLineEdit, QPlainTextEdit, QTextEdit, QComboBox, QSpinBox { background: #000904; color: #66ff66; border: 1px solid #245c32; border-radius: 0; padding: 4px; }
QLineEdit:focus, QPlainTextEdit:focus, QTextEdit:focus, QComboBox:focus, QSpinBox:focus { border-color: #66ff66; }
QLabel#document-format { color: #78dce8; }
QLabel#document-position { color: #d4edda; }
QLabel#document-mode { color: #ffd966; }
QLabel#command-message, QLabel#line-command-message { color: #ffd966; }
QComboBox::drop-down { border: 0; border-left: 1px solid #245c32; width: 20px; }
QAbstractItemView { background: #000904; alternate-background-color: #06150a; color: #66ff66; border: 1px solid #245c32; outline: 0; }
QAbstractItemView::item:selected { background: #66ff66; color: #000904; }
QHeaderView::section { background: #06150a; color: #78dce8; padding: 5px; border: 0; border-bottom: 1px solid #245c32; border-right: 1px solid #245c32; }
QTabWidget::pane { border: 1px solid #245c32; }
QTabBar::tab { background: #06150a; color: #4a9b58; padding: 6px 14px; border: 1px solid #245c32; border-bottom: 0; margin-right: 3px; }
QTabBar::tab:selected { color: #d4edda; background: #092312; border-top: 2px solid #78dce8; }
QTabBar::tab:hover { color: #66ff66; }
QDockWidget { color: #66ff66; }
QDockWidget::title { background: #06150a; color: #78dce8; border-bottom: 1px solid #245c32; padding: 6px; }
QStatusBar { border-top: 1px solid #245c32; }
QStatusBar::item { border: 0; }
QStatusBar QLabel { padding: 3px 8px; color: #4a9b58; }
QGroupBox { border: 1px solid #245c32; margin-top: 12px; padding-top: 8px; }
QGroupBox::title { color: #78dce8; subcontrol-origin: margin; left: 8px; padding: 0 4px; }
QCheckBox::indicator, QRadioButton::indicator { width: 12px; height: 12px; border: 1px solid #4a9b58; background: #000904; }
QCheckBox::indicator:checked, QRadioButton::indicator:checked { background: #66ff66; border: 2px solid #000904; outline: 1px solid #66ff66; }
QScrollBar:vertical { background: #06150a; width: 14px; margin: 0; border-left: 1px solid #245c32; }
QScrollBar:horizontal { background: #06150a; height: 14px; margin: 0; border-top: 1px solid #245c32; }
QScrollBar::handle:vertical { background: #245c32; min-height: 24px; margin: 2px; }
QScrollBar::handle:horizontal { background: #245c32; min-width: 24px; margin: 2px; }
QScrollBar::handle:hover { background: #4a9b58; }
QScrollBar::add-line, QScrollBar::sub-line { width: 0; height: 0; }
QScrollBar::add-page, QScrollBar::sub-page { background: transparent; }
QSplitter::handle { background: #245c32; }
QToolTip { color: #b4ffb4; background: #06150a; border: 1px solid #4a9b58; padding: 4px; }
)QSS";
/** ispfStyle задаёт роли оформления панелей ISPF по динамическому свойству
 * ispf: подписи, текст панели только для чтения (без рамки, как подпись), поля
 * ввода, пункты выбора и функциональные клавиши. Поле
 * подчёркнуто цветом Dim: Border даёт контраст ниже 3:1. Фокус и наведение
 * кнопок показываются инверсией. */
QString ispfStyle() {
    const auto color = [](QRgb rgb) { return QColor(rgb).name(); };
    return QStringLiteral(R"QSS(
QLabel[ispf="title"] { color: %1; }
QLabel[ispf="prompt"] { color: %2; }
QLabel[ispf="text"] { color: %3; }
QLabel[ispf="emphasis"] { color: %4; }
QLabel[ispf="error"] { color: %5; }
QLabel[ispf="warning"] { color: %6; }
QLabel[ispf="info"] { color: %7; }
QPlainTextEdit[ispf="text"] { color: %3; background: transparent; border: 0; padding: 0; }
QLineEdit[ispf="entry"] { color: %1; border: 0; border-bottom: 1px solid %8; padding: 0 1px; }
QPushButton[ispf="choice"], QPushButton[ispf="key"] { background: transparent; border: 0; padding: 0 1px; }
QPushButton[ispf="choice"] { text-align: left; }
QPushButton[ispf="choice"]:focus, QPushButton[ispf="choice"]:hover, QPushButton[ispf="key"]:focus, QPushButton[ispf="key"]:hover { background: %2; color: %9; }
)QSS")
        .arg(color(terminal::Cyan), color(terminal::Foreground), color(terminal::White), color(terminal::Bright),
             color(terminal::Red), color(terminal::Yellow), color(terminal::Blue), color(terminal::Dim),
             color(terminal::Background));
}
}
QFont terminalFont() {
    auto *application = qobject_cast<QApplication *>(QCoreApplication::instance());
    if (!application)
        throw std::runtime_error("нет GUI application для шрифта");
    auto family = application->property("uniedit-terminal-font-family").toString();
    if (family.isEmpty()) {
        initializeTerminalResources();
        const int id = QFontDatabase::addApplicationFont(QStringLiteral(":/uniedit/fonts/3270-Regular.ttf"));
        const auto families = QFontDatabase::applicationFontFamilies(id);
        if (id < 0 || families.isEmpty())
            throw std::runtime_error("встроенный шрифт 3270 недоступен");
        family = families.first();
        QFont candidate(family, 12);
        const auto raw = QRawFont::fromFont(candidate);
        // Проверяем исходный face, а не Qt fallback: русский текст должен
        // сохранять ту же терминальную геометрию, что и латиница.
        bool russian = raw.isValid() && raw.supportsCharacter(0x0401) && raw.supportsCharacter(0x0451);
        for (uint32_t code = 0x0410; code <= 0x044f; ++code)
            russian = russian && raw.supportsCharacter(code);
        if (!russian)
            throw std::runtime_error("шрифт 3270 не содержит русского алфавита");
        application->setProperty("uniedit-terminal-font-family", family);
    }
    QFont font(family, 12);
    font.setStyleHint(QFont::TypeWriter);
    font.setFixedPitch(true);
    font.setHintingPreference(QFont::PreferFullHinting);
    return font;
}
void applyTerminalTheme(QApplication &application) {
    if (application.property("uniedit-terminal-theme").toBool())
        return;
    const auto font = terminalFont();
    application.setWindowIcon(QIcon(QStringLiteral(":/uniedit/icons/uniedit.png")));
    application.setStyle(QStyleFactory::create(QStringLiteral("Fusion")));
    // QStyleSheetStyle::updateStyleSheetFont сохраняет наследование шрифта с этим атрибутом.
    application.setAttribute(Qt::AA_UseStyleSheetPropagationInWidgetStyles);
    QPalette palette;
    for (auto group : {QPalette::Active, QPalette::Inactive, QPalette::Disabled}) {
        const QColor text(group == QPalette::Disabled ? terminal::Dim : terminal::Foreground);
        palette.setColor(group, QPalette::Window, QColor(terminal::Background));
        palette.setColor(group, QPalette::Base, QColor(terminal::Background));
        palette.setColor(group, QPalette::AlternateBase, QColor(terminal::Surface));
        palette.setColor(group, QPalette::WindowText, text);
        palette.setColor(group, QPalette::Text, text);
        palette.setColor(group, QPalette::Button, QColor(terminal::Surface));
        palette.setColor(group, QPalette::ButtonText, text);
        palette.setColor(group, QPalette::BrightText, QColor(terminal::Yellow));
        palette.setColor(group, QPalette::Highlight, QColor(terminal::Foreground));
        palette.setColor(group, QPalette::HighlightedText, QColor(terminal::Background));
        palette.setColor(group, QPalette::ToolTipBase, QColor(terminal::Surface));
        palette.setColor(group, QPalette::ToolTipText, QColor(terminal::Bright));
        palette.setColor(group, QPalette::PlaceholderText, QColor(terminal::Dim));
        palette.setColor(group, QPalette::Link, QColor(terminal::Cyan));
        palette.setColor(group, QPalette::Light, QColor(terminal::Dim));
        palette.setColor(group, QPalette::Midlight, QColor(terminal::Border));
        palette.setColor(group, QPalette::Mid, QColor(terminal::Border));
        palette.setColor(group, QPalette::Dark, QColor(terminal::Background));
        palette.setColor(group, QPalette::Shadow, QColor(terminal::Background));
    }
    application.setPalette(palette);
    application.setStyleSheet(QString::fromLatin1(terminalStyle) + ispfStyle());
    // Шрифт ставится после stylesheet: первая установка stylesheet создаёт
    // QStyleSheetStyle и заново заполняет хеш шрифтов по классам из темы
    // платформы (на Windows — меню, статус, подсказки, заголовки доков,
    // списки и таблицы). QApplication::setFont без имени класса этот хеш
    // очищает, и все классы получают шрифт 3270.
    application.setFont(font);
    application.setProperty("uniedit-terminal-theme", true);
    // Первая подстановка шрифта для символа вне 3270 (эмодзи) на платформе windows
    // занимает 1,2–1,6 с и выполнялась бы на GUI-потоке при первой отрисовке такого
    // текста: страница Follow с U+1F642 показывалась позже срока 1 с. Состояние
    // подстановки общее для процесса, поэтому его заранее строит фоновый поток.
    // ~QApplication первым вызывает post routines, и ~QThreadPool дожидается задачи.
    if (!fontWarmup) {
        fontWarmup = new QThreadPool;
        qAddPostRoutine(finishFontWarmup);
    }
    fontWarmup->start(
        [font] { QFontMetrics(font).horizontalAdvance(QString::fromUcs4(U"\U0001F642")); });
}
void applyTerminalEditorStyle(ScintillaEditBase *editor) {
    if (!editor)
        throw std::runtime_error("нет виджета проекции");
    const auto font = terminalFont();
#ifdef Q_OS_MACOS
    // Прямой вывод длинных строк в QWidget на macOS задерживает навигацию.
    editor->send(SCI_SETBUFFEREDDRAW, true);
#endif
    editor->setFont(font);
    const auto family = font.family().toUtf8();
    editor->sends(SCI_STYLESETFONT, STYLE_DEFAULT, family.constData());
    editor->send(SCI_STYLESETSIZEFRACTIONAL, STYLE_DEFAULT, int(font.pointSizeF() * 100));
    editor->send(SCI_STYLESETFORE, STYLE_DEFAULT, bgr(terminal::Foreground));
    editor->send(SCI_STYLESETBACK, STYLE_DEFAULT, bgr(terminal::Background));
    editor->send(SCI_STYLECLEARALL);
    editor->send(SCI_STYLESETFORE, STYLE_LINENUMBER, bgr(terminal::Dim));
    editor->send(SCI_STYLESETBACK, STYLE_LINENUMBER, bgr(terminal::Surface));
    editor->send(SCI_STYLESETFORE, STYLE_BRACELIGHT, bgr(terminal::Background));
    editor->send(SCI_STYLESETBACK, STYLE_BRACELIGHT, bgr(terminal::Bright));
    editor->send(SCI_STYLESETFORE, STYLE_BRACEBAD, bgr(terminal::Red));
    editor->send(SCI_SETCARETFORE, bgr(terminal::Bright));
    editor->send(SCI_SETCARETSTYLE, CARETSTYLE_BLOCK);
    editor->send(SCI_SETCARETLINEBACK, bgr(terminal::CurrentLine));
    editor->send(SCI_SETSELFORE, true, bgr(terminal::Background));
    editor->send(SCI_SETSELBACK, true, bgr(terminal::Foreground));
    editor->send(SCI_SETWHITESPACEFORE, true, bgr(terminal::Dim));
    configureEditorEndings(editor);
    editor->send(SCI_SETFOLDMARGINCOLOUR, true, bgr(terminal::Surface));
    editor->send(SCI_SETFOLDMARGINHICOLOUR, true, bgr(terminal::Surface));
    editor->send(SCI_SETEDGECOLOUR, bgr(terminal::Border));
}
void configureEditorEndings(ScintillaEditBase *editor) {
    const char *endings[] = {"\r", "\n", "\r\n"};
    const char *arrows[] = {"←", "↓", "↵"};
    for (int i = 0; i < 3; ++i) {
        const auto key = reinterpret_cast<uptr_t>(endings[i]);
        editor->sends(SCI_SETREPRESENTATION, key, arrows[i]);
        editor->send(SCI_SETREPRESENTATIONAPPEARANCE, key, SC_REPRESENTATION_PLAIN);
        editor->send(SCI_SETREPRESENTATIONCOLOUR, key, 0xff000000u | bgr(terminal::Dim));
    }
}
}
