#include "panel_memory.h"
#include "bridge_internal.h"
#include <QApplication>
#include <QCheckBox>
#include <QComboBox>
#include <QDialog>
#include <QEvent>
#include <QJsonDocument>
#include <QLineEdit>
#include <QSpinBox>
#include <QTimer>

namespace uniedit {
namespace {
/** Значения панелей «панель → {поле → значение}»; живут в GUI-потоке. */
QJsonObject memory;
/** Очередь событий окна; пуста до создания главного окна (в тестах панелей). */
NativeEventSink memorySink;
/** Недоставленное из-за занятой очереди состояние повторяется таймером. */
bool memoryPending = false;
/** Пределы держат состояние в границах записи профиля (64 КиБ). */
constexpr int maxPanels = 64, maxFields = 64, maxText = 4096;

/** Панели без собственных настроек либо с отдельным хранением не запоминаются. */
bool remembered(const QDialog *dialog) {
    const auto name = dialog->objectName();
    return !name.isEmpty() && name != QStringLiteral("uniedit-profile-dialog") && name != QStringLiteral("uniedit-help");
}

/** Элемент запоминается по objectName; служебные элементы Qt и временные поля — нет. */
bool candidate(const QWidget *widget) {
    const auto name = widget->objectName();
    return !name.isEmpty() && !name.startsWith(QStringLiteral("qt_")) && !widget->property("uniedit-transient").toBool();
}

/** Передаёт всё состояние в Go; при занятой очереди повторяет позже. */
void flushMemory() {
    if (!memoryPending || !memorySink)
        return;
    const auto data = QJsonDocument(memory).toJson(QJsonDocument::Compact);
    ue_event event{};
    event.kind = UE_EVENT_PANEL_STATE;
    if (ue_payload_create(reinterpret_cast<const uint8_t *>(data.constData()), uint64_t(data.size()), &event.payload_handle) != UE_OK)
        return;
    if (memorySink(event) == UE_OK) {
        memoryPending = false;
        return;
    }
    ue_payload_free(event.payload_handle);
    if (qApp)
        QTimer::singleShot(50, qApp, [] { flushMemory(); });
}

/** Записывает значения панели и передаёт состояние, если оно изменилось. */
void store(const QString &panel, const QJsonObject &values) {
    if (values.isEmpty() || memory.value(panel).toObject() == values)
        return;
    if (!memory.contains(panel) && memory.size() >= maxPanels)
        return;
    memory.insert(panel, values);
    memoryPending = true;
    flushMemory();
}

/** Собирает текущие значения запоминаемых элементов панели. */
QJsonObject collect(const QDialog *dialog) {
    QJsonObject values;
    for (const auto *widget : dialog->findChildren<QWidget *>()) {
        if (!candidate(widget) || values.size() >= maxFields)
            continue;
        const auto name = widget->objectName();
        if (const auto *box = qobject_cast<const QCheckBox *>(widget))
            values.insert(name, box->isChecked());
        else if (const auto *combo = qobject_cast<const QComboBox *>(widget))
            values.insert(name, combo->currentText().left(maxText));
        else if (const auto *spin = qobject_cast<const QSpinBox *>(widget))
            values.insert(name, spin->value());
        else if (const auto *line = qobject_cast<const QLineEdit *>(widget);
                 line && line->property("uniedit-remember").toBool() && line->text().size() <= maxText)
            values.insert(name, line->text());
    }
    return values;
}

/** Подставляет сохранённые значения в элементы панели. */
void restore(QDialog *dialog) {
    const auto values = memory.value(dialog->objectName()).toObject();
    if (values.isEmpty())
        return;
    for (auto *widget : dialog->findChildren<QWidget *>()) {
        if (!candidate(widget) || !values.contains(widget->objectName()))
            continue;
        const auto value = values.value(widget->objectName());
        if (auto *box = qobject_cast<QCheckBox *>(widget); box && value.isBool())
            box->setChecked(value.toBool());
        else if (auto *combo = qobject_cast<QComboBox *>(widget); combo && value.isString()) {
            if (const auto index = combo->findText(value.toString()); index >= 0)
                combo->setCurrentIndex(index);
        } else if (auto *spin = qobject_cast<QSpinBox *>(widget); spin && value.isDouble())
            spin->setValue(value.toInt());
        else if (auto *line = qobject_cast<QLineEdit *>(widget);
                 line && value.isString() && line->property("uniedit-remember").toBool())
            line->setText(value.toString());
    }
}

/** PanelMemoryFilter подставляет значения при первом показе панели. */
class PanelMemoryFilter final : public QObject {
  public:
    explicit PanelMemoryFilter(QDialog *dialog) : QObject(dialog), dialog_(dialog) {}

  protected:
    bool eventFilter(QObject *watched, QEvent *event) override {
        if (watched == dialog_ && event->type() == QEvent::Show && !restored_) {
            restored_ = true;
            if (remembered(dialog_))
                restore(dialog_);
        }
        return QObject::eventFilter(watched, event);
    }

  private:
    QDialog *dialog_;
    bool restored_ = false;
};
} // namespace

void installPanelMemory(QDialog *dialog) {
    dialog->installEventFilter(new PanelMemoryFilter(dialog));
    // Значения запоминаются при любом закрытии: изменённые флажки не приходится ставить
    // снова и после отмены панели.
    QObject::connect(dialog, &QDialog::finished, dialog, [dialog] {
        if (remembered(dialog))
            store(dialog->objectName(), collect(dialog));
    });
}

QJsonValue rememberedValue(const QString &panel, const QString &field) {
    return memory.value(panel).toObject().value(field);
}

void rememberValue(const QString &panel, const QString &field, const QJsonValue &value) {
    auto values = memory.value(panel).toObject();
    values.insert(field, value);
    store(panel, values);
}

void setPanelMemorySink(NativeEventSink sink) { memorySink = std::move(sink); }

void loadPanelMemory(const QJsonObject &dialogs) {
    memory = dialogs;
    memoryPending = false;
}
} // namespace uniedit
