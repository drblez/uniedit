#include "main_window.h"
#include "big_file_view.h"
#include "terminal_theme.h"
#include "view_layout.h"
#include "ScintillaEditBase.h"
#include <QFontMetricsF>
#include <QAction>
#include <QApplication>
#include <QMenu>
#include <QScrollBar>
#include <QTabWidget>

namespace uniedit {
namespace {
bool integer(const QJsonValue &value, int first, int last) {
    return value.isDouble() && value.toDouble() == value.toInt() &&
           value.toInt() >= first && value.toInt() <= last;
}

QFont fittedFont(QAbstractScrollArea *area, QFont font, int columns) {
    auto *editor = qobject_cast<ScintillaEditBase *>(area);
    int inset = 0, zoom = 0;
    if (editor) {
        inset = int(editor->send(SCI_GETMARGINLEFT) + editor->send(SCI_GETMARGINRIGHT));
        for (int margin = 0; margin < 5; ++margin)
            inset += int(editor->send(SCI_GETMARGINWIDTHN, margin));
        zoom = int(editor->send(SCI_GETZOOM));
    } else {
        inset = static_cast<BigFileView *>(area)->rulerInset();
    }
    int width = area->maximumViewportSize().width() - inset;
    // maximumViewportSize не вычитает полосу ScrollBarAsNeeded: резервируем
    // её ширину, чтобы появление полосы при уменьшении высоты не меняло шрифт.
    if (area->verticalScrollBarPolicy() == Qt::ScrollBarAsNeeded)
        width -= area->verticalScrollBar()->sizeHint().width();
    int low = 100, high = 9600;
    while (low < high) {
        const int middle = (low + high + 1) / 2;
        font.setPointSizeF(std::max(1.0, middle / 100.0 + zoom));
        const QFontMetricsF metrics(font, area->viewport());
        if (metrics.horizontalAdvance(QLatin1Char('M')) * columns <= width)
            low = middle;
        else
            high = middle - 1;
    }
    font.setPointSizeF(low / 100.0);
    return font;
}

void editorFont(ScintillaEditBase *editor, const QFont &font) {
    if (editor->property("uniedit-display-font").value<QFont>() == font) return;
    const auto top = editorViewportOffset(editor);
    const auto horizontal = uint64_t(editor->send(SCI_GETXOFFSET));
    editor->setFont(font);
    const auto family = font.family().toUtf8();
    for (int style = 0; style <= STYLE_MAX; ++style) {
        editor->sends(SCI_STYLESETFONT, style, family.constData());
        editor->send(SCI_STYLESETSIZEFRACTIONAL, style, qRound(font.pointSizeF() * 100));
    }
    editor->setProperty("uniedit-display-font", font);
    if (editor->property("uniedit-projection").toInt() == UE_WINDOWED)
        sourceNumberMargin(editor, editor->property("uniedit-source-number-max").toULongLong());
    else if (editor->property("uniedit-projection").toInt() == UE_FULL)
        lineNumberMargin(editor, UE_FULL);
    scrollEditorViewport(editor, top, horizontal);
}

void editorPresentation(ScintillaEditBase *editor, const QJsonObject &settings) {
    const auto previous = editor->property("uniedit-text-settings");
    if (previous.isValid() && previous.value<QJsonObject>() == settings) return;
    editor->send(SCI_SETVIEWWS, settings.value("whitespace").toBool() ? SCWS_VISIBLEALWAYS : SCWS_INVISIBLE);
    editor->send(SCI_SETVIEWEOL, settings.value("endings").toBool());
    editor->send(SCI_SETINDENTATIONGUIDES, settings.value("guides").toBool() ? SC_IV_LOOKBOTH : SC_IV_NONE);
    editor->send(SCI_SETTABWIDTH, settings.value("tab_width").toInt(4));
    editor->send(SCI_SETUSETABS, !settings.value("spaces").toBool());
    editor->setProperty("uniedit-auto-indent", settings.value("auto_indent").toBool());
    editor->setProperty("uniedit-match-braces", settings.value("match_braces").toBool(true));
    editor->send(SCI_SETENDATLASTLINE, !settings.value("scroll_past_end").toBool());
    const auto edge = settings.value("edge").toInt();
    editor->send(SCI_SETEDGECOLUMN, edge);
    editor->send(SCI_SETEDGEMODE, edge ? EDGE_LINE : EDGE_NONE);
    editor->setProperty("uniedit-text-settings", settings);
}
} // namespace

bool MainWindow::validDisplaySettings(const QJsonValue &value) {
    if (value.isUndefined()) return true;
    if (!value.isObject()) return false;
    const auto settings = value.toObject();
    const auto family = settings.value("family");
    const char *flags[] = {"whitespace", "endings", "guides", "spaces", "scroll_past_end", "auto_indent", "match_braces", "ui_match_text"};
    for (const auto *flag : flags)
        if (settings.contains(flag) && !settings.value(flag).isBool()) return false;
    if (settings.contains("tab_width") && !integer(settings.value("tab_width"), 1, 16)) return false;
    if (settings.contains("edge") && !integer(settings.value("edge"), 0, 500)) return false;
    const auto interfaceFamily = settings.value("ui_family");
    if (!interfaceFamily.isUndefined() && (!interfaceFamily.isString() ||
        interfaceFamily.toString().isEmpty() || interfaceFamily.toString().size() > 256)) return false;
    if (settings.contains("ui_size") && !integer(settings.value("ui_size"), 6, 72)) return false;
    return family.isString() &&
           !family.toString().isEmpty() && family.toString().size() <= 256 &&
           integer(settings.value("size"), 6, 72) && settings.value("fit").isBool() &&
           integer(settings.value("rows"), 5, 200) && integer(settings.value("columns"), 20, 500);
}

void MainWindow::updateDisplayFonts() {
    auto font = terminalFont();
    if (!displaySettings_.isEmpty()) {
        font.setFamily(displaySettings_.value("family").toString());
        font.setPointSize(displaySettings_.value("size").toInt());
    }
    for (const auto &entry : views_) {
        auto *widget = entry.second.widget.data();
        auto *editor = qobject_cast<ScintillaEditBase *>(widget);
        auto *browse = dynamic_cast<BigFileView *>(widget);
        auto *area = editor ? static_cast<QAbstractScrollArea *>(editor) : browse;
        QFont chosen = font;
        if (displaySettings_.value("fit").toBool()) {
            auto *measure = browse && browse->wrappedEditor() ? browse->wrappedEditor() : area;
            chosen = fittedFont(measure, font, displaySettings_.value("columns").toInt());
        }
        if (editor) {
            editorPresentation(editor, displaySettings_);
            editorFont(editor, chosen);
        }
        if (browse) {
            browse->setFont(chosen);
            if (auto *wrapped = browse->findChild<ScintillaEditBase *>()) {
                editorPresentation(wrapped, displaySettings_);
                editorFont(wrapped, chosen);
            }
        }
    }
    auto interfaceFont = terminalFont();
    if (displaySettings_.contains("ui_family")) {
        interfaceFont.setFamily(displaySettings_.value("ui_family").toString());
        interfaceFont.setStyleHint(QFont::AnyStyle);
        interfaceFont.setFixedPitch(false);
    }
    interfaceFont.setPointSize(displaySettings_.value("ui_size").toInt(12));
    if (displaySettings_.value("ui_match_text").toBool()) {
        double size = font.pointSizeF();
        const auto current = views_.find(active());
        if (current != views_.end()) {
            auto *widget = current->second.widget.data();
            size = widget->font().pointSizeF();
            auto *editor = qobject_cast<ScintillaEditBase *>(widget);
            if (auto *browse = dynamic_cast<BigFileView *>(widget)) editor = browse->wrappedEditor();
            if (editor) size = std::max(1.0, editor->send(SCI_STYLEGETSIZEFRACTIONAL, STYLE_DEFAULT) / 100.0 + editor->send(SCI_GETZOOM));
        }
        interfaceFont.setPointSizeF(size);
    }
    if (QApplication::font() != interfaceFont) QApplication::setFont(interfaceFont);
    refresh();
}

void MainWindow::developmentActions(QMenu *menu) {
    auto *lines = menu->addMenu(QStringLiteral("Строки и отступы"));
    const auto add = [this](QMenu *parent, unsigned command, const QString &title, const QKeySequence &key) {
        auto *action = parent->addAction(title);
        action->setObjectName(QStringLiteral("text-command-%1").arg(command));
        action->setShortcut(key); textActions_.push_back(action);
        connect(action, &QAction::triggered, this, [this, command] {
            const auto found = views_.find(active());
            if (found == views_.end()) return;
            auto *editor = qobject_cast<ScintillaEditBase *>(found->second.widget.data());
            queueEditorTextCommand(editor, command);
        });
    };
    add(lines, SCI_SELECTIONDUPLICATE, QStringLiteral("Дублировать строку или выделение"), QKeySequence(Qt::CTRL | Qt::Key_D));
    add(lines, SCI_MOVESELECTEDLINESUP, QStringLiteral("Переместить строки вверх"), QKeySequence(Qt::ALT | Qt::Key_Up));
    add(lines, SCI_MOVESELECTEDLINESDOWN, QStringLiteral("Переместить строки вниз"), QKeySequence(Qt::ALT | Qt::Key_Down));
    lines->addSeparator();
    add(lines, SCI_TAB, QStringLiteral("Увеличить отступ"), QKeySequence(Qt::CTRL | Qt::Key_BracketRight));
    add(lines, SCI_BACKTAB, QStringLiteral("Уменьшить отступ"), QKeySequence(Qt::CTRL | Qt::Key_BracketLeft));
    auto *letterCase = menu->addMenu(QStringLiteral("Регистр выделения"));
    add(letterCase, SCI_UPPERCASE, QStringLiteral("ПРОПИСНЫЕ"), QKeySequence(Qt::CTRL | Qt::SHIFT | Qt::Key_U));
    add(letterCase, SCI_LOWERCASE, QStringLiteral("строчные"), QKeySequence(Qt::CTRL | Qt::Key_U));
}
} // namespace uniedit
