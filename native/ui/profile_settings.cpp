#include "profile_settings.h"
#include "command_bar.h"
#include "ispf_panel.h"
#include "line_command_gutter.h"
#include "main_window.h"
#include "panel_memory.h"
#include "results_panel.h"
#include "big_file_view.h"
#include "terminal_theme.h"
#include "ScintillaEditBase.h"
#include <QAction>
#include <QCheckBox>
#include <QComboBox>
#include <QFontComboBox>
#include <QGridLayout>
#include <QJsonDocument>
#include <QJsonArray>
#include <QKeySequenceEdit>
#include <QLabel>
#include <QLineEdit>
#include <QRegularExpression>
#include <QSet>
#include <QToolBar>
#include <QTabWidget>
#include <QTabBar>
#include <QSignalBlocker>
#include <QSpinBox>
#include <QHBoxLayout>
#include <algorithm>
#include <iterator>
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
/** Надписи полей клавиш дословно по макету 16, в порядке configurable[]. */
const QString keyLabels[] = {
    QStringLiteral("Новый . . . . . . ."),
    QStringLiteral("Открыть… . . . . ."),
    QStringLiteral("Сохранить . . . . ."),
    QStringLiteral("Отменить  . . . . ."),
    QStringLiteral("Повторить . . . . ."),
    QStringLiteral("Выделить всё  . . ."),
    QStringLiteral("Копировать  . . . ."),
    QStringLiteral("Вырезать . . . . . . ."),
    QStringLiteral("Вставить . . . . . . ."),
    QStringLiteral("Найти… . . . . . . . ."),
    QStringLiteral("Найти далее  . . . . ."),
    QStringLiteral("Заменить… . . . . . ."),
    QStringLiteral("Перейти к строке… . ."),
    QStringLiteral("Command ===> . . . . .")};
static_assert(std::size(keyLabels) == std::size(configurable));
/** Ширина одной колонки экрана 3270 в пикселях шрифта виджета. */
int column(const QWidget *widget) {
  return QFontMetrics(widget->font()).horizontalAdvance(QLatin1Char('M'));
}
/** Системные сочетания нельзя переназначать действию приложения. */
bool reserved(const QKeySequence &key) {
  const auto text = key.toString(QKeySequence::PortableText).toLower();
  // F1 открывает справку по текущему месту: назначение её действию меню сделало бы
  // сочетание неоднозначным, и Qt не выполнил бы ни одно из действий.
  return text == QStringLiteral("f1") || text == QStringLiteral("alt+f4") ||
         text == QStringLiteral("ctrl+alt+del") ||
         text.contains(QStringLiteral("meta+"));
}

std::function<QJsonObject()> displayControls(IspfPanel *box, const QJsonObject &input) {
  const auto settings = input.value("dialogs").toObject().value("$display").toObject();
  const auto initial = terminalFont();
  auto *grid = new QGridLayout;
  auto *family = new QFontComboBox(box);
  family->setObjectName("profile-font-family");
  family->setFontFilters(QFontComboBox::MonospacedFonts);
  family->setCurrentFont(QFont(settings.value("family").toString(initial.family())));
  auto *size = new QSpinBox(box);
  size->setObjectName("profile-font-size");
  size->setRange(6, 72); size->setSuffix(QStringLiteral(" пт"));
  size->setValue(settings.value("size").toInt(initial.pointSize()));
  auto *fit = box->flag(QStringLiteral("Подбирать размер по числу столбцов"), "profile-font-fit");
  fit->setChecked(settings.value("fit").toBool());
  auto *rows = new QSpinBox(box), *columns = new QSpinBox(box);
  rows->setObjectName("profile-font-rows"); rows->setRange(5, 200);
  columns->setObjectName("profile-font-columns"); columns->setRange(20, 500);
  rows->setValue(settings.value("rows").toInt(25));
  columns->setValue(settings.value("columns").toInt(80));
  const auto label = [box](const QString &text, QWidget *field) {
    auto *value = new QLabel(text, box);
    value->setProperty("ispf", QStringLiteral("prompt")); value->setBuddy(field);
    field->setAccessibleName(text);
    return value;
  };
  grid->addWidget(label(QStringLiteral("Шрифт текста"), family), 0, 0);
  grid->addWidget(family, 0, 1);
  grid->addWidget(label(QStringLiteral("Размер"), size), 1, 0);
  grid->addWidget(size, 1, 1, Qt::AlignLeft);
  grid->addWidget(fit, 2, 0, 1, 2);
  auto *dimensions = new QHBoxLayout;
  dimensions->addWidget(label(QStringLiteral("Строк"), rows)); dimensions->addWidget(rows);
  dimensions->addWidget(label(QStringLiteral("Столбцов"), columns)); dimensions->addWidget(columns);
  dimensions->addStretch(); grid->addLayout(dimensions, 3, 0, 1, 2);
  auto *preview = new QLabel(QStringLiteral("АБВ абв 0123456789 — ABC abc"), box);
  preview->setObjectName("profile-font-preview");
  preview->setTextFormat(Qt::PlainText);
  grid->addWidget(preview, 4, 0, 1, 2);
  const auto update = [=] {
    QFont font = family->currentFont(); font.setPointSize(size->value());
    preview->setFont(font);
    size->setEnabled(!fit->isChecked());
    rows->setEnabled(fit->isChecked()); columns->setEnabled(fit->isChecked());
  };
  QObject::connect(family, &QFontComboBox::currentFontChanged, box, update);
  QObject::connect(size, &QSpinBox::valueChanged, box, update);
  QObject::connect(fit, &QCheckBox::toggled, box, update);
  update();
  auto *hint = new QLabel(QStringLiteral("Размер шрифта определяется шириной и числом столбцов. "
      "Число строк — ориентир: при нехватке высоты используется прокрутка, шрифт не уменьшается."), box);
  hint->setWordWrap(true); hint->setProperty("ispf", QStringLiteral("text"));
  grid->addWidget(hint, 5, 0, 1, 2);
  box->body()->addLayout(grid, 5, 0, 1, 2);
  return [=] {
    return QJsonObject{{"family", family->currentFont().family()}, {"size", size->value()},
                       {"fit", fit->isChecked()}, {"rows", rows->value()}, {"columns", columns->value()}};
  };
}

std::function<QJsonObject()> editingControls(IspfPanel *box, const QJsonObject &input) {
  const auto settings = input.value("dialogs").toObject().value("$display").toObject();
  auto *grid = new QGridLayout;
  const std::pair<const char *, QString> flags[] = {
      {"whitespace", QStringLiteral("Показывать пробелы и табуляцию")},
      {"endings", QStringLiteral("Показывать окончания строк")},
      {"guides", QStringLiteral("Показывать направляющие отступов")},
      {"spaces", QStringLiteral("Вставлять пробелы вместо табуляции")},
      {"scroll_past_end", QStringLiteral("Прокручивать ниже конца файла")},
      {"auto_indent", QStringLiteral("Сохранять отступ при переходе на новую строку")},
      {"match_braces", QStringLiteral("Подсвечивать парные скобки")}};
  QList<QCheckBox *> fields;
  for (const auto &[key, title] : flags) {
    auto *field = box->flag(title, qPrintable(QStringLiteral("profile-%1").arg(key)));
    field->setChecked(settings.value(key).toBool(QByteArray(key) == "match_braces")); fields.append(field);
    grid->addWidget(field, fields.size() - 1, 0, 1, 2);
  }
  auto *tabs = new QSpinBox(box), *edge = new QSpinBox(box);
  tabs->setObjectName("profile-tab-width"); tabs->setRange(1, 16);
  tabs->setValue(settings.value("tab_width").toInt(4));
  edge->setObjectName("profile-edge-column"); edge->setRange(0, 500);
  edge->setSpecialValueText(QStringLiteral("нет"));
  edge->setValue(settings.value("edge").toInt());
  const auto label = [box](const QString &text, QWidget *field) {
    auto *value = new QLabel(text, box);
    value->setProperty("ispf", QStringLiteral("prompt")); value->setBuddy(field);
    field->setAccessibleName(text); return value;
  };
  grid->addWidget(label(QStringLiteral("Ширина табуляции"), tabs), 7, 0);
  grid->addWidget(tabs, 7, 1, Qt::AlignLeft);
  grid->addWidget(label(QStringLiteral("Отметка столбца"), edge), 8, 0);
  grid->addWidget(edge, 8, 1, Qt::AlignLeft);
  auto *hint = new QLabel(QStringLiteral("Параметры правки действуют в редакторе и при просмотре с переносом строк."), box);
  hint->setWordWrap(true); hint->setProperty("ispf", QStringLiteral("text"));
  grid->addWidget(hint, 9, 0, 1, 2);
  box->body()->addLayout(grid, 6, 0, 1, 2);
  return [=] {
    QJsonObject values{{"tab_width", tabs->value()}, {"edge", edge->value()}};
    for (int index = 0; index < fields.size(); ++index)
      values.insert(QString::fromLatin1(flags[index].first), fields[index]->isChecked());
    return values;
  };
}

std::function<QJsonObject()> interfaceControls(IspfPanel *box, const QJsonObject &input) {
  const auto settings = input.value("dialogs").toObject().value("$display").toObject();
  const auto initial = terminalFont();
  auto *grid = new QGridLayout;
  auto *family = new QFontComboBox(box);
  family->setObjectName("profile-interface-family");
  family->setCurrentFont(QFont(settings.value("ui_family").toString(initial.family())));
  auto *size = new QSpinBox(box);
  size->setObjectName("profile-interface-size");
  size->setRange(6, 72); size->setSuffix(QStringLiteral(" пт"));
  size->setValue(settings.value("ui_size").toInt(initial.pointSize()));
  const auto label = [box](const QString &text, QWidget *field) {
    auto *value = new QLabel(text, box);
    value->setProperty("ispf", QStringLiteral("prompt")); value->setBuddy(field);
    field->setAccessibleName(text); return value;
  };
  grid->addWidget(label(QStringLiteral("Шрифт интерфейса"), family), 0, 0);
  grid->addWidget(family, 0, 1);
  grid->addWidget(label(QStringLiteral("Размер интерфейса"), size), 1, 0);
  grid->addWidget(size, 1, 1, Qt::AlignLeft);
  auto *match = box->flag(QStringLiteral("Размер интерфейса как у текста"), "profile-interface-match");
  match->setChecked(settings.value("ui_match_text").toBool());
  size->setEnabled(!match->isChecked());
  QObject::connect(match, &QCheckBox::toggled, size, [size](bool checked) { size->setEnabled(!checked); });
  grid->addWidget(match, 2, 0, 1, 2);
  auto *hint = new QLabel(QStringLiteral("Настройка действует на диалоги, строку состояния и панели. "
      "Меню Windows и Linux также используют этот шрифт. Размер текста берётся из текущей вкладки."), box);
  hint->setWordWrap(true); hint->setProperty("ispf", QStringLiteral("text"));
  grid->addWidget(hint, 3, 0, 1, 2);
  box->body()->addLayout(grid, 7, 0, 1, 2);
  return [=] {
    return QJsonObject{{"ui_family", family->currentFont().family()}, {"ui_size", size->value()},
                       {"ui_match_text", match->isChecked()}};
  };
}
} // namespace
ue_status MainWindow::profile(const ue_request &request,
                              const QByteArray &payload, ue_event *reply) {
  if (request.arg0 > 3 || (request.arg0 == 0 && request.arg1) ||
      (request.arg0 == 1 && request.arg1 > 1) || request.flags ||
      request.view_handle || request.document_id || request.expected_revision ||
      request.window_generation || payload.size() > 65536)
    return UE_INVALID;
  if(request.arg0==3) {
    QJsonParseError error;
    const auto doc=QJsonDocument::fromJson(payload,&error);
    if(error.error!=QJsonParseError::NoError || !doc.isArray())return UE_INVALID;
    const auto ids=doc.array();
    if(ids.isEmpty() || ids.size()>256 || request.arg1>uint64_t(tabs_->count()) ||
       uint64_t(ids.size())>uint64_t(tabs_->count())-request.arg1)return UE_INVALID;
    std::vector<QWidget *> targets;
    QSet<qulonglong> seen;
    for(const auto &value:ids) {
      bool valid=false;const auto id=value.toString().toULongLong(&valid);
      if(!valid || !id || seen.contains(id))return UE_INVALID;
      seen.insert(id);QWidget *target=nullptr;
      for(int i=0;i<tabs_->count();++i) {
        auto *widget=tabs_->widget(i);
        const auto found=views_.find(widget->property("uniedit-view").toULongLong());
        if(found!=views_.end() && found->second.document==id){target=widget;break;}
      }
      if(!target)return UE_STALE_HANDLE;
      targets.push_back(target);
    }
    // Полная проверка страницы предшествует изменениям; widgets остаются Qt-owned.
    {const QSignalBlocker block(tabs_);
      for(size_t i=0;i<targets.size();++i)tabs_->tabBar()->moveTab(tabs_->indexOf(targets[i]),int(request.arg1+i));}
    refresh();return UE_OK;
  }
  if (request.arg0 == 2) {
    if (!reply || !payload.isEmpty() || request.arg1 > uint64_t(tabs_->count()))
      return UE_INVALID;
    QJsonArray ids;
    QJsonObject zooms;
    for (int i=int(request.arg1), end=std::min(tabs_->count(),int(request.arg1)+256);i<end;++i) {
      const auto handle=tabs_->widget(i)->property("uniedit-view").toULongLong();
      const auto found=views_.find(handle);
      if(found==views_.end())return UE_STALE_HANDLE;
      ids.append(QString::number(qulonglong(found->second.document)));
      auto *widget=found->second.widget.data();
      auto *editor=qobject_cast<ScintillaEditBase *>(widget);
      if(auto *browse=dynamic_cast<BigFileView *>(widget))editor=browse->wrappedEditor();
      const int zoom=editor?int(editor->send(SCI_GETZOOM)):widget->property("uniedit-zoom").toInt();
      zooms.insert(QString::number(qulonglong(found->second.document)),zoom);
    }
    const auto found=views_.find(active());
    reply->arg0=found==views_.end()?0:found->second.document;
    reply->arg1=uint64_t(tabs_->count());
    const auto dock=dockWidgetArea(results_);
    QJsonObject panels{{"commands",!command_->parentWidget()->isHidden()},
                       {"lines",!gutter_->isHidden()}, {"results",!results_->isHidden()},
                       {"dock",dock==Qt::LeftDockWidgetArea?"left":dock==Qt::RightDockWidgetArea?"right":"bottom"}};
    auto dialogs=panelMemorySnapshot();
    dialogs.insert("$shell",QJsonObject{{"geometry",QString::fromLatin1(saveGeometry().toBase64())},
                                       {"layout",QString::fromLatin1(saveState(1).toBase64())}});
    const auto data=QJsonDocument(QJsonObject{{"panels",panels},{"tabs",ids},{"zooms",zooms},{"dialogs",dialogs}}).toJson(QJsonDocument::Compact);
    return ue_payload_create(reinterpret_cast<const uint8_t *>(data.constData()),uint64_t(data.size()),&reply->payload_handle);
  }
  QJsonParseError error;
  const auto doc = QJsonDocument::fromJson(payload, &error);
  if (error.error != QJsonParseError::NoError || !doc.isObject())
    return UE_INVALID;
  const auto object = doc.object(), panels = object.value("panels").toObject(),
             keys = object.value("shortcuts").toObject();
  const auto name = object.value("name").toString(),
             dock = panels.value("dock").toString();
  // Схема 2 добавляет запомненные значения панелей (dialogs); схема 1 их не содержит.
  const auto schema = object.value("schema").toInt();
  const auto dialogs = object.value("dialogs");
  if ((schema != 1 && schema != 2) || (schema == 1 && !dialogs.isUndefined()) ||
      !(dialogs.isUndefined() || dialogs.isObject()) ||
      !validDisplaySettings(dialogs.toObject().value("$display")) ||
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
  for (const auto *action : textActions_)
    if (!action->shortcut().isEmpty())
      seen.insert(action->shortcut().toString(QKeySequence::PortableText).toLower());
  seen.insert(QStringLiteral("f11"));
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
  ue_event toggleReply{};
  toggle.kind = UE_CMD_COMMAND_TOGGLE;
  toggle.arg0 = panels.value("commands").toBool() ? 1 : 2;
  // Toggle ABI: 1 show, 2 hide. Значения не создают edit delta.
  auto status = command(toggle, {}, toggleReply);
  if (status != UE_OK)
    return status;
  toggle.kind = UE_CMD_LINE_TOGGLE;
  toggle.arg0 = panels.value("lines").toBool() ? 1 : 2;
  status = gutter_->execute(toggle, {}, toggleReply);
  if (status != UE_OK)
    return status;
  addDockWidget(dock == "left"    ? Qt::LeftDockWidgetArea
                : dock == "right" ? Qt::RightDockWidgetArea
                                  : Qt::BottomDockWidgetArea,
                results_);
  results_->setVisible(panels.value("results").toBool());
  setProperty("uniedit-profile", name);
  loadPanelMemory(dialogs.toObject());
  displaySettings_ = dialogs.toObject().value("$display").toObject();
  updateDisplayFonts();
  if (request.arg1 == 1) {
    const auto shell=dialogs.toObject().value("$shell").toObject();
    // Qt хранит normalGeometry/максимизацию и корректирует положение после
    // смены мониторов. Размеры и dock layout восстанавливаются только при старте.
    const auto geometry=shell.value("geometry").toString().toLatin1();
    const auto layout=shell.value("layout").toString().toLatin1();
    if(!geometry.isEmpty())restoreGeometry(QByteArray::fromBase64(geometry));
    if(!layout.isEmpty())restoreState(QByteArray::fromBase64(layout),1);
  }
  return UE_OK;
}
QDialog *profileDialog(QWidget *parent, const QJsonObject &input,
                       std::function<void(QByteArray)> finish) {
  // Панель ISPF по макету 16 вместо QFormLayout с английскими OK/Cancel.
  auto *box = new IspfPanel(parent, QStringLiteral("Настройки редактора"));
  box->setObjectName("uniedit-profile-dialog");
  auto *body = box->body();
  body->setColumnStretch(1, 1);
  const auto prompt = [box](const QString &text, QWidget *buddy) {
    auto *label = new QLabel(text, box);
    label->setTextFormat(Qt::PlainText);
    label->setProperty("ispf", QStringLiteral("prompt"));
    label->setBuddy(buddy);
    // Точки-заполнители оформляют экран и не произносятся экранным диктором.
    buddy->setAccessibleName(QString(text).remove(
        QRegularExpression(QStringLiteral("(\\s+\\.)+\\s*$"))));
    return label;
  };
  auto *name = new QComboBox(box);
  name->setObjectName("profile-name");
  name->addItems({"Classic", "ISPF Enhanced"});
  name->setCurrentText(input.value("name").toString());
  body->addWidget(prompt(QStringLiteral("Профиль . . . . . . ."), name), 0, 0);
  body->addWidget(name, 0, 1, Qt::AlignLeft);
  auto *commands = box->flag(QStringLiteral("Command ===>"), "profile-commands");
  auto *lines = box->flag(QStringLiteral("Строковые команды"), "profile-lines");
  auto *results = box->flag(QStringLiteral("Результаты"), "profile-results");
  auto panels = input.value("panels").toObject();
  commands->setChecked(panels.value("commands").toBool());
  lines->setChecked(panels.value("lines").toBool());
  results->setChecked(panels.value("results").toBool());
  auto *panelsLabel = new QLabel(QStringLiteral("Панели  . . . . . . ."), box);
  panelsLabel->setTextFormat(Qt::PlainText);
  panelsLabel->setProperty("ispf", QStringLiteral("prompt"));
  panelsLabel->setBuddy(commands);
  body->addWidget(panelsLabel, 1, 0);
  body->addWidget(commands, 1, 1, Qt::AlignLeft);
  body->addWidget(lines, 2, 1, Qt::AlignLeft);
  body->addWidget(results, 3, 1, Qt::AlignLeft);
  // На экране расположение по-русски, в данных Go — bottom/left/right.
  auto *dock = new QComboBox(box);
  dock->setObjectName("profile-dock");
  dock->addItem(QStringLiteral("снизу"), QStringLiteral("bottom"));
  dock->addItem(QStringLiteral("слева"), QStringLiteral("left"));
  dock->addItem(QStringLiteral("справа"), QStringLiteral("right"));
  dock->setCurrentIndex(dock->findData(panels.value("dock").toString()));
  body->addWidget(prompt(QStringLiteral("Расположение выдачи ."), dock), 4, 0);
  body->addWidget(dock, 4, 1, Qt::AlignLeft);
  QObject::connect(name, &QComboBox::currentTextChanged, box,
                   [=](const QString &value) {
                     commands->setChecked(value == "ISPF Enhanced");
                     lines->setChecked(value == "ISPF Enhanced");
                   });
  const auto display = displayControls(box, input);
  const auto editing = editingControls(box, input);
  const auto interface = interfaceControls(box, input);
  body->setRowMinimumHeight(8, box->fontMetrics().height());
  auto *note = new QLabel(
      QStringLiteral("Клавиши. Неизменённое поле сохраняет штатные клавиши; "
                     "очистка изменённого сочетания отключает его. Поле "
                     "принимает одно сочетание. Пока курсор в поле сочетания, "
                     "клавиши записываются; Tab завершает ввод. Затем Enter "
                     "применяет, F3/F12 закрывают панель. Кнопки доступны мышью."),
      box);
  note->setTextFormat(Qt::PlainText);
  note->setProperty("ispf", QStringLiteral("text"));
  note->setWordWrap(true);
  body->addWidget(note, 9, 0, 1, 2);
  // Только явно изменённые editors становятся overrides: пустой начальный
  // editor не отключает platform default. Пользователь может очистить уже
  // заданный key.
  auto keys = input.value("shortcuts").toObject();
  auto changed = std::make_shared<QJsonObject>(keys);
  // Две колонки по 7 полей в порядке configurable[], поля сдвинуты на одну
  // колонку экрана вправо от надписей тела, как в макете 16.
  auto *grid = new QGridLayout;
  grid->setContentsMargins(column(box), 0, 0, 0);
  grid->setVerticalSpacing(0);
  grid->setHorizontalSpacing(column(box));
  grid->setColumnMinimumWidth(2, 3 * column(box));
  const int half = int(std::size(configurable) + 1) / 2;
  for (size_t index = 0; index < std::size(configurable); ++index) {
    const auto id = configurable[index];
    auto *edit = new QKeySequenceEdit(
        QKeySequence::fromString(
            keys.value(QString::number(qulonglong(id))).toString(),
            QKeySequence::PortableText),
        box);
    edit->setMaximumSequenceLength(1);
    edit->setObjectName(QStringLiteral("profile-key-%1").arg(id));
    // Внутреннее поле QKeySequenceEdit оформляется как поле ввода панели.
    edit->findChild<QLineEdit *>()->setProperty("ispf", QStringLiteral("entry"));
    const int row = int(index) % half, at = int(index) / half * 3;
    grid->addWidget(prompt(keyLabels[index], edit), row, at);
    grid->addWidget(edit, row, at + 1);
    QObject::connect(edit, &QKeySequenceEdit::keySequenceChanged, box,
                     [changed, id](const QKeySequence &key) {
                       (*changed)[QString::number(qulonglong(id))] =
                           key.toString(QKeySequence::PortableText);
                     });
  }
  body->addLayout(grid, 10, 0, 1, 2);
  body->setRowStretch(11, 1);
  box->key(Qt::Key_Return, QStringLiteral("Применить"), "key-enter",
           [box] { box->accept(); });
  box->key(Qt::Key_F4, QStringLiteral("Список"), "key-f4", {});
  box->key(Qt::Key_F3, QStringLiteral("Выход"), "key-f3",
           [box] { box->reject(); });
  box->key(Qt::Key_F12, QStringLiteral("Отмена"), "key-f12",
           [box] { box->reject(); });
  name->setFocus();
  QObject::connect(box, &QDialog::finished, box, [=](int result) {
    if (result != QDialog::Accepted) {
      finish({});
      return;
    }
    auto memory = panelMemorySnapshot();
    auto textSettings = display();
    const auto editSettings = editing();
    for (auto it = editSettings.begin(); it != editSettings.end(); ++it)
      textSettings.insert(it.key(), it.value());
    const auto interfaceSettings = interface();
    for (auto it = interfaceSettings.begin(); it != interfaceSettings.end(); ++it)
      textSettings.insert(it.key(), it.value());
    memory.insert("$display", textSettings);
    QJsonObject p{{"schema", 2},
                  {"name", name->currentText()},
                  {"conflict_policy", "reject"},
                  {"shortcuts", *changed},
                  {"dialogs", memory},
                  {"panels", QJsonObject{{"commands", commands->isChecked()},
                                         {"lines", lines->isChecked()},
                                         {"results", results->isChecked()},
                                         {"dock", dock->currentData().toString()}}}};
    finish(QJsonDocument(p).toJson(QJsonDocument::Compact));
  });
  return box;
}
} // namespace uniedit
