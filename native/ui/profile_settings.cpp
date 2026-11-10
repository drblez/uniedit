#include "profile_settings.h"
#include "command_bar.h"
#include "line_command_gutter.h"
#include "main_window.h"
#include "results_panel.h"
#include <QAction>
#include <QCheckBox>
#include <QComboBox>
#include <QDialogButtonBox>
#include <QFormLayout>
#include <QJsonDocument>
#include <QKeySequenceEdit>
#include <QSet>
#include <QToolBar>
#include <algorithm>
#include <memory>

namespace uniedit {
namespace {
/** Список настраиваемых IDs ограничивает схему preferences, а не документ. */
const uint64_t configurable[] = {
    UE_ACTION_NEW,       UE_ACTION_OPEN,      UE_ACTION_SAVE,
    UE_ACTION_UNDO,      UE_ACTION_REDO,      UE_ACTION_SELECT_ALL,
    UE_ACTION_COPY,      UE_ACTION_CUT,       UE_ACTION_PASTE,
    UE_ACTION_FIND,      UE_ACTION_FIND_NEXT, UE_ACTION_REPLACE,
    UE_ACTION_GOTO_LINE, UE_ACTION_COMMAND};
/** Системные сочетания нельзя переназначать действию приложения. */
bool reserved(const QKeySequence &key) {
  const auto text = key.toString(QKeySequence::PortableText).toLower();
  return text == QStringLiteral("alt+f4") ||
         text == QStringLiteral("ctrl+alt+del") ||
         text.contains(QStringLiteral("meta+"));
}
} // namespace
ue_status MainWindow::profile(const ue_request &request,
                              const QByteArray &payload) {
  if (request.arg0 > 1 || request.arg1 || request.flags ||
      request.view_handle || request.document_id || request.expected_revision ||
      request.window_generation || payload.size() > 65536)
    return UE_INVALID;
  QJsonParseError error;
  const auto doc = QJsonDocument::fromJson(payload, &error);
  if (error.error != QJsonParseError::NoError || !doc.isObject())
    return UE_INVALID;
  const auto object = doc.object(), panels = object.value("panels").toObject(),
             keys = object.value("shortcuts").toObject();
  const auto name = object.value("name").toString(),
             dock = panels.value("dock").toString();
  if (object.value("schema").toInt() != 1 ||
      (name != "Classic" && name != "ISPF Enhanced") ||
      object.value("conflict_policy").toString() != "reject" ||
      (dock != "bottom" && dock != "right" && dock != "left"))
    return UE_INVALID;
  auto effective = defaults_;
  for (auto it = keys.begin(); it != keys.end(); ++it) {
    bool valid = false;
    auto id = it.key().toULongLong(&valid);
    if (!valid ||
        std::find(std::begin(configurable), std::end(configurable), id) ==
            std::end(configurable) ||
        !it.value().isString())
      return UE_INVALID;
    const auto text = it.value().toString();
    const auto key = QKeySequence::fromString(text, QKeySequence::PortableText);
    if ((!text.isEmpty() && key.isEmpty()) || key.count() > 1 || reserved(key))
      return UE_INVALID;
    effective[id] = key;
  }
  // Проверяем против всех QAction, в том числе не редактируемых этим диалогом.
  QSet<QString> seen;
  for (const auto &entry : effective) {
    const auto key =
        entry.second.toString(QKeySequence::PortableText).toLower();
    if (!key.isEmpty()) {
      if (seen.contains(key))
        return UE_INVALID;
      seen.insert(key);
    }
  }
  if (!request.arg0)
    return UE_OK;
  for (const auto &entry : effective)
    actions_.at(entry.first)->setShortcut(entry.second);
  ue_request toggle{};
  ue_event reply{};
  toggle.kind = UE_CMD_COMMAND_TOGGLE;
  toggle.arg0 = panels.value("commands").toBool() ? 1 : 2;
  // Toggle ABI: 1 show, 2 hide. Значения не создают edit delta.
  auto status = command(toggle, {}, reply);
  if (status != UE_OK)
    return status;
  toggle.kind = UE_CMD_LINE_TOGGLE;
  toggle.arg0 = panels.value("lines").toBool() ? 1 : 2;
  status = gutter_->execute(toggle, {}, reply);
  if (status != UE_OK)
    return status;
  addDockWidget(dock == "left"    ? Qt::LeftDockWidgetArea
                : dock == "right" ? Qt::RightDockWidgetArea
                                  : Qt::BottomDockWidgetArea,
                results_);
  results_->setVisible(panels.value("results").toBool());
  setProperty("uniedit-profile", name);
  return UE_OK;
}
QDialog *profileDialog(QWidget *parent, const QJsonObject &input,
                       std::function<void(QByteArray)> finish) {
  auto *box = new QDialog(parent);
  box->setObjectName("uniedit-profile-dialog");
  box->setWindowTitle(QStringLiteral("Профиль и клавиши"));
  auto *layout = new QFormLayout(box);
  auto *name = new QComboBox(box);
  name->setObjectName("profile-name");
  name->addItems({"Classic", "ISPF Enhanced"});
  name->setCurrentText(input.value("name").toString());
  layout->addRow(QStringLiteral("Профиль"), name);
  auto *commands = new QCheckBox(box), *lines = new QCheckBox(box),
       *results = new QCheckBox(box);
  commands->setObjectName("profile-commands");
  lines->setObjectName("profile-lines");
  results->setObjectName("profile-results");
  auto panels = input.value("panels").toObject();
  commands->setChecked(panels.value("commands").toBool());
  lines->setChecked(panels.value("lines").toBool());
  results->setChecked(panels.value("results").toBool());
  layout->addRow(QStringLiteral("Command ===>"), commands);
  layout->addRow(QStringLiteral("Строковые команды"), lines);
  layout->addRow(QStringLiteral("Результаты"), results);
  auto *dock = new QComboBox(box);
  dock->addItems({"bottom", "left", "right"});
  dock->setCurrentText(panels.value("dock").toString());
  layout->addRow(QStringLiteral("Расположение выдачи"), dock);
  QObject::connect(name, &QComboBox::currentTextChanged, box,
                   [=](const QString &value) {
                     commands->setChecked(value == "ISPF Enhanced");
                     lines->setChecked(value == "ISPF Enhanced");
                   });
  // Только явно изменённые editors становятся overrides: пустой начальный
  // editor не отключает platform default. Пользователь может очистить уже
  // заданный key.
  auto keys = input.value("shortcuts").toObject();
  auto changed = std::make_shared<QJsonObject>(keys);
  for (auto id : configurable) {
    auto *edit = new QKeySequenceEdit(
        QKeySequence::fromString(
            keys.value(QString::number(qulonglong(id))).toString(),
            QKeySequence::PortableText),
        box);
    edit->setMaximumSequenceLength(1);
    edit->setObjectName(QStringLiteral("profile-key-%1").arg(id));
    auto *command =
        parent->findChild<QAction *>(QStringLiteral("action-%1").arg(id));
    edit->setToolTip(
        QStringLiteral("Неизменённое поле сохраняет штатные клавиши. Очистка "
                       "изменённого сочетания отключает его."));
    layout->addRow(command ? command->text() : QStringLiteral("Команда"), edit);
    QObject::connect(edit, &QKeySequenceEdit::keySequenceChanged, box,
                     [changed, id](const QKeySequence &key) {
                       (*changed)[QString::number(qulonglong(id))] =
                           key.toString(QKeySequence::PortableText);
                     });
  }
  auto *buttons = new QDialogButtonBox(
      QDialogButtonBox::Ok | QDialogButtonBox::Cancel, box);
  layout->addRow(buttons);
  QObject::connect(buttons, &QDialogButtonBox::accepted, box, &QDialog::accept);
  QObject::connect(buttons, &QDialogButtonBox::rejected, box, &QDialog::reject);
  QObject::connect(box, &QDialog::finished, box, [=](int result) {
    if (result != QDialog::Accepted) {
      finish({});
      return;
    }
    QJsonObject p{{"schema", 1},
                  {"name", name->currentText()},
                  {"conflict_policy", "reject"},
                  {"shortcuts", *changed},
                  {"panels", QJsonObject{{"commands", commands->isChecked()},
                                         {"lines", lines->isChecked()},
                                         {"results", results->isChecked()},
                                         {"dock", dock->currentText()}}}};
    finish(QJsonDocument(p).toJson(QJsonDocument::Compact));
  });
  return box;
}
} // namespace uniedit
