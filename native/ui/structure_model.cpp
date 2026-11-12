#include "structure_model.h"
#include "panel_memory.h"
#include "bridge_internal.h"
#include "search_dialog.h"
#include <QCheckBox>
#include <QComboBox>
#include <QHBoxLayout>
#include <QItemSelectionModel>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLabel>
#include <QPlainTextEdit>
#include <QPushButton>
#include <QSet>
#include <QSpinBox>
#include <QStringDecoder>
#include <QTreeView>
#include <QVBoxLayout>

namespace uniedit {
QModelIndex StructureModel::index(int row, int column,
                                  const QModelIndex &parent) const {
  if (column != 0 || row < 0)
    return {};
  if (!parent.isValid())
    return row == 0 && page_.document ? createIndex(0, 0, quintptr(1))
                                      : QModelIndex{};
  if (parent.internalId() == 1 && row < int(page_.rows.size()))
    return createIndex(row, 0, quintptr(row + 2));
  return {};
}
QModelIndex StructureModel::parent(const QModelIndex &child) const {
  return child.isValid() && child.internalId() > 1
             ? createIndex(0, 0, quintptr(1))
             : QModelIndex{};
}
int StructureModel::rowCount(const QModelIndex &parent) const {
  if (!parent.isValid())
    return page_.document ? 1 : 0;
  return parent.internalId() == 1 ? int(page_.rows.size()) : 0;
}
int StructureModel::columnCount(const QModelIndex &) const { return 1; }
QVariant StructureModel::data(const QModelIndex &index, int role) const {
  if (!index.isValid())
    return {};
  if (index.internalId() == 1) {
    if (role == Qt::DisplayRole)
      return page_.title;
    if (role == Qt::UserRole)
      return QVariant::fromValue<qulonglong>(page_.parent);
    return {};
  }
  const auto row = index.internalId() - 2;
  if (row >= page_.rows.size())
    return {};
  const auto &item = page_.rows[row];
  if (role == Qt::DisplayRole)
    return item.name + QStringLiteral(" · ") + item.kind;
  if (role == Qt::UserRole)
    return QVariant::fromValue<qulonglong>(item.id);
  if (role == Qt::UserRole + 1)
    return item.children;
  if (role == Qt::UserRole + 2)
    return item.kind;
  return {};
}
void StructureModel::apply(StructurePage page) {
  beginResetModel();
  page_ = std::move(page);
  endResetModel();
}
StructureDock::StructureDock(NativeEventSink sink, QWidget *parent)
    : QDockWidget(QStringLiteral("Структура"), parent), sink_(std::move(sink)) {
  setObjectName("structure-dock");
  auto *body = new QWidget(this);
  setWidget(body);
  auto *layout = new QVBoxLayout(body);
  auto *buttons = new QHBoxLayout;
  auto button = [&](const QString &title, const char *name,
                    std::function<void()> action) {
    auto *item = new QPushButton(title, body);
    item->setObjectName(name);
    buttons->addWidget(item);
    QObject::connect(item, &QPushButton::clicked, body, [action] {
      guarded([&] {
        action();
        return UE_OK;
      });
    });
  };
  button(QStringLiteral("Раскрыть"), "structure-expand", [this] {
    if (tree_->currentIndex().data(Qt::UserRole + 1).toBool())
      send(1, selected());
  });
  button(QStringLiteral("В текст"), "structure-navigate",
         [this] { send(2, selected()); });
  button(QStringLiteral("Копировать путь / значение"), "structure-copy",
         [this] { send(3, selected()); });
  layout->addLayout(buttons);
  buttons = new QHBoxLayout;
  button(QStringLiteral("Родитель"), "structure-up", [this] {
    if (model_->page().up)
      send(1, model_->page().up);
  });
  button(QStringLiteral("К корню"), "structure-root", [this] { send(5, 0); });
  button(QStringLiteral("Предыдущие"), "structure-previous", [this] {
    const auto &p = model_->page();
    if (p.first)
      send(1, p.parent, p.first - std::min(p.first, uint64_t(128)));
  });
  button(QStringLiteral("Следующие"), "structure-next", [this] {
    const auto &p = model_->page();
    if (p.first < p.total && p.total - p.first > 128)
      send(1, p.parent, p.first + 128);
  });
  button(QStringLiteral("Курсор → дерево"), "structure-cursor",
         [this] { send(4, 0); });
  layout->addLayout(buttons);
  status_ = new QLabel(body);
  status_->setTextFormat(Qt::PlainText);
  status_->setWordWrap(true);
  layout->addWidget(status_);
  model_ = new StructureModel(body);
  tree_ = new QTreeView(body);
  tree_->setObjectName("structure-tree");
  tree_->setModel(model_);
  tree_->setHeaderHidden(true);
  tree_->setEditTriggers(QAbstractItemView::NoEditTriggers);
  installHeaderMemory(tree_->header(),QStringLiteral("structure-tree"));
  layout->addWidget(tree_);
  QObject::connect(tree_->selectionModel(),
                   &QItemSelectionModel::currentChanged, body,
                   [this](const QModelIndex &index, const QModelIndex &) {
                     if (index.isValid() && index.internalId() > 1 &&
                         index.data(Qt::UserRole + 2).toString() != "value")
                       send(2, index.data(Qt::UserRole).toULongLong());
                   });
  QObject::connect(tree_, &QTreeView::doubleClicked, body,
                   [this](const QModelIndex &index) {
                     if (index.data(Qt::UserRole + 1).toBool())
                       send(1, index.data(Qt::UserRole).toULongLong());
                   });
  retry_.setInterval(25);
  QObject::connect(&retry_, &QTimer::timeout, this, [this] {
    guarded([&] {
      if (pending_ && sink_(*pending_) == UE_OK)
        pending_.reset();
      return UE_OK;
    });
  });
  retry_.start();
  hide();
}
uint64_t StructureDock::selected() const {
  auto index = tree_->currentIndex();
  return index.isValid() ? index.data(Qt::UserRole).toULongLong()
                         : model_->page().parent;
}
void StructureDock::send(uint64_t action, uint64_t node, uint64_t first) {
  guarded([&] {
    const auto &p = model_->page();
    if (pending_ || !p.document)
      return UE_BUSY;
    ue_event e{};
    e.kind = UE_EVENT_STRUCTURE;
    e.document_id = p.document;
    e.revision = p.revision;
    e.window_generation = p.generation;
    e.request_id = node;
    e.arg0 = action;
    e.arg1 = first;
    pending_ = e;
    if (sink_(e) == UE_OK)
      pending_.reset();
    return UE_OK;
  });
}
ue_status StructureDock::apply(const QByteArray &payload) {
  if (payload.size() > UE_MAX_PAYLOAD_BYTES)
    return UE_INVALID;
  QStringDecoder decoder(QStringDecoder::Utf8);
  decoder(payload);
  if (decoder.hasError())
    return UE_INVALID;
  QJsonParseError error;
  const auto doc = QJsonDocument::fromJson(payload, &error);
  if (error.error != QJsonParseError::NoError || !doc.isObject())
    return UE_INVALID;
  const auto object = doc.object();
  StructurePage p;
  auto number = [&](const char *key, uint64_t &out) {
    bool ok = false;
    out = object.value(QLatin1String(key)).toString().toULongLong(&ok);
    return ok;
  };
  if (!number("document", p.document) || !number("root", p.root) ||
      !number("revision", p.revision) || !number("generation", p.generation) ||
      !number("parent", p.parent) || !number("up", p.up) ||
      !number("first", p.first) || !number("total", p.total) || !p.document ||
      !p.root || !p.revision || !p.generation || p.first > p.total ||
      !object.value("rows").isArray())
    return UE_INVALID;
  p.title = object.value("title").toString();
  p.status = object.value("status").toString();
  if (p.title.size() > 2048 || p.title.contains(QChar(0)))
    return UE_INVALID;
  const auto rows = object.value("rows").toArray();
  if (rows.size() > 128 || uint64_t(rows.size()) > p.total - p.first)
    return UE_INVALID;
  QSet<qulonglong> seen;
  for (const auto &value : rows) {
    if (!value.isObject())
      return UE_INVALID;
    const auto row = value.toObject();
    bool ok = false;
    StructureRow item;
    item.id = row.value("id").toString().toULongLong(&ok);
    if (!ok || !item.id || seen.contains(item.id))
      return UE_INVALID;
    seen.insert(item.id);
    item.name = row.value("name").toString();
    item.kind = row.value("kind").toString();
    item.children = row.value("children").toBool();
    if (item.name.size() > 2048 || item.name.contains(QChar(0)) ||
        item.kind.size() > 64)
      return UE_INVALID;
    p.rows.push_back(std::move(item));
  }
  pending_.reset();
  model_->apply(std::move(p));
  tree_->expand(model_->index(0, 0));
  status_->setText(
      QStringLiteral("%1–%2 из %3 · Раскрывается только текущая страница")
          .arg(model_->page().total ? model_->page().first + 1 : 0)
          .arg(model_->page().first + model_->page().rows.size())
          .arg(model_->page().total));
  show();
  return UE_OK;
}
void StructureDock::clear() {
  pending_.reset();
  model_->apply({});
  status_->clear();
  hide();
}
void SearchDialog::xpathMode() {
  filterMode(false);
  setProperty("uniedit-memory-key","xpath-search");
  setTitle(QStringLiteral("XPath 1.0"));
  all_->setText(executeShortcutName()+QStringLiteral("=Выполнить XPath"));
  // Надписи полей находятся по buddy; поле замены в режиме XPath (вид замены,
  // search_transfer.cpp) несёт префиксы пространств имён (макет 8).
  for (auto *label : findChildren<QLabel *>()) {
    if (label->buddy() == pattern_)
      label->setText(QStringLiteral("Выражение XPath:"));
    else if (label->buddy() == replacement_)
      label->setText(
          QStringLiteral("Префиксы (JSON, например {\"p\":\"urn:x\"}):"));
  }
  message(QStringLiteral("XPath 1.0: пути, predicates и стандартные функции. "
                         "Внешние и пользовательские функции недоступны."),
          "info");
}
} // namespace uniedit
