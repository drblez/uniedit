// go:build integration

#include "ScintillaEditBase.h"
#include <QAction>
#include <QApplication>
#include <QCheckBox>
#include <QDialog>
#include <QFontComboBox>
#include <QJsonDocument>
#include <QJsonObject>
#include <QSpinBox>
#include <QStatusBar>
#include <QTabWidget>
#include <atomic>

namespace {
std::atomic<bool> settingsAnswered{false};
std::atomic<uint64_t> textState[10]{};
QWidget *shell() {
    for (auto *widget : QApplication::topLevelWidgets())
        if (widget->objectName() == "uniedit-main-window") return widget;
    return nullptr;
}
}

extern "C" int ue_probe_development_settings(const char *json) {
    const auto settings = QJsonDocument::fromJson(QByteArray(json)).object();
    settingsAnswered = false;
    return QMetaObject::invokeMethod(qApp, [settings] {
        auto *window = shell();
        if (!window) return;
        for (auto *dialog : window->findChildren<QDialog *>("uniedit-profile-dialog")) {
            if (!dialog->isVisible()) continue;
            const std::pair<const char *, const char *> numbers[] = {
                {"size", "profile-font-size"}, {"rows", "profile-font-rows"},
                {"columns", "profile-font-columns"}, {"tab_width", "profile-tab-width"}, {"edge", "profile-edge-column"},
                {"ui_size", "profile-interface-size"}};
            for (const auto &[key, name] : numbers)
                if (settings.contains(key)) dialog->findChild<QSpinBox *>(name)->setValue(settings.value(key).toInt());
            dialog->findChild<QCheckBox *>("profile-font-fit")->setChecked(settings.value("fit").toBool());
            if (settings.contains("ui_match_text"))
                dialog->findChild<QCheckBox *>("profile-interface-match")->setChecked(settings.value("ui_match_text").toBool());
            const char *flags[] = {"whitespace", "endings", "guides", "spaces", "auto_indent", "match_braces", "scroll_past_end"};
            for (const auto *key : flags)
                if (settings.contains(key)) dialog->findChild<QCheckBox *>(QStringLiteral("profile-%1").arg(key))->setChecked(settings.value(key).toBool());
            dialog->accept(); settingsAnswered = true; return;
        }
    }, Qt::QueuedConnection);
}
extern "C" int ue_probe_development_answered() { return settingsAnswered.load(); }

extern "C" int ue_probe_development_command(unsigned message) {
    return QMetaObject::invokeMethod(qApp, [message] {
        if (auto *window = shell())
            if (auto *action = window->findChild<QAction *>(QStringLiteral("text-command-%1").arg(message)))
                action->trigger();
    }, Qt::QueuedConnection);
}

extern "C" int ue_probe_development_state(uint64_t token) {
    return QMetaObject::invokeMethod(qApp, [token] {
        auto *window = shell();
        if (!window) return;
        auto *tabs = window->findChild<QTabWidget *>("document-tabs");
        auto *editor = qobject_cast<ScintillaEditBase *>(tabs->currentWidget());
        if (!editor) return;
        textState[1] = editor->send(SCI_STYLEGETSIZEFRACTIONAL, 0);
        textState[2] = editor->send(SCI_GETTABWIDTH);
        textState[3] = editor->send(SCI_GETUSETABS);
        textState[4] = editor->property("uniedit-auto-indent").toBool();
        textState[5] = editor->send(SCI_GETVIEWWS) && editor->send(SCI_GETVIEWEOL) &&
                       editor->send(SCI_GETINDENTATIONGUIDES) && editor->send(SCI_GETEDGECOLUMN) == 100;
        auto *ruler = window->findChild<QWidget *>("column-ruler");
        const auto y = ruler->mapTo(window, QPoint(0, 0)).y() - editor->mapTo(window, QPoint(0, 0)).y();
        textState[6] = ruler->isVisible() && y < 0 && y + ruler->height() <= editor->viewport()->y();
        textState[7] = editor->property("uniedit-view").toULongLong();
        textState[8] = qRound(QApplication::font().pointSizeF() * 100);
        textState[9] = qRound(window->findChild<QStatusBar *>()->font().pointSizeF() * 100);
        textState[0] = token;
    }, Qt::QueuedConnection);
}
extern "C" uint64_t ue_probe_development_field(int field) { return textState[field].load(); }
