#include "results_panel.h"
#include "result_options.h"
#include "panel_memory.h"
#include <QJsonDocument>
#include <QJsonObject>
#include <QApplication>
#include <QHeaderView>
#include <QHBoxLayout>
#include <QLabel>
#include <QLineEdit>
#include <QKeyEvent>
#include <QPainter>
#include <QPushButton>
#include <QStyledItemDelegate>
#include <QScopeGuard>
#include <QStyle>
#include <QTableView>
#include <QTabWidget>
#include <QTextLayout>
#include <QTextCharFormat>
#include <QVBoxLayout>
#include <QtEndian>
#include <algorithm>
#include <memory>
#include <limits>

namespace uniedit {
namespace {
/** Рисует только ограниченный preview; диапазоны переведены из UTF-8 в UTF-16. */
class ResultsDelegate final : public QStyledItemDelegate {
  public:
    /** @param parent QObject владелец delegate. */
    explicit ResultsDelegate(QObject *parent) : QStyledItemDelegate(parent) {}
    /** @param painter Активный GUI painter; @param option Геометрия/палитра Qt.
     * @param index Локальный preview index. Диск/worker в paint не вызываются. */
    void paint(QPainter *painter, const QStyleOptionViewItem &option, const QModelIndex &index) const override {
        auto opt = option;
        initStyleOption(&opt, index);
        const auto content = opt.text;
        opt.text.clear();
        const auto *style = opt.widget ? opt.widget->style() : QApplication::style();
        style->drawControl(QStyle::CE_ItemViewItem, &opt, painter, opt.widget);
        const auto *model = static_cast<const ResultsModel *>(index.model());
        QTextLayout layout(content, opt.font);
        QTextOption textOption; textOption.setWrapMode(QTextOption::NoWrap);
        layout.setTextOption(textOption);
        QList<QTextLayout::FormatRange> formats;
        // Мнемоники и блоки xHH инвертированы, как в редакторе; подсветка совпадений
        // добавляется позже и перекрывает их.
        for (const auto &blob : model->blobs(index)) {
            QTextLayout::FormatRange range;
            range.start = blob.first; range.length = blob.second - blob.first;
            range.format.setBackground(opt.palette.color(QPalette::Text));
            range.format.setForeground(opt.palette.color(QPalette::Base));
            formats.append(range);
        }
        for (const auto &span : model->highlights(index)) {
            QTextLayout::FormatRange range;
            range.start = span.first; range.length = span.second - span.first;
            range.format.setBackground(opt.palette.color(QPalette::Highlight));
            range.format.setForeground(opt.palette.color(QPalette::HighlightedText));
            if (range.length) formats.append(range);
        }
        layout.setFormats(formats);
        layout.beginLayout(); auto line = layout.createLine();
        if (line.isValid()) line.setLineWidth(std::max(0, opt.rect.width() - 8));
        layout.endLayout();
        painter->save(); painter->setClipRect(opt.rect);
        painter->setPen(opt.palette.color(opt.state & QStyle::State_Selected ? QPalette::HighlightedText : QPalette::Text));
        const QPointF origin(opt.rect.left() + 4, opt.rect.top() + (opt.rect.height() - opt.fontMetrics.height()) / 2);
        layout.draw(painter, origin);
        // Пустой regexp не имеет glyph для фона: показываем точную caret-границу,
        // включая пустую исходную строку, а не подсвечиваем соседний символ.
        painter->setPen(QPen(opt.palette.color(QPalette::BrightText), 2));
        for (const auto &span : model->highlights(index)) if (span.first == span.second) {
            const qreal x = origin.x() + (line.isValid() ? line.cursorToX(span.first) : 0);
            painter->drawLine(QPointF(x, origin.y()), QPointF(x, origin.y() + opt.fontMetrics.height()));
        }
        painter->restore();
    }
};
/** Безопасные enum подписи, отдельно для полноты и актуальности. */
QString statusText(const ResultsState &state) {
    const QStringList labels{QString(), QStringLiteral("Ожидает"), QStringLiteral("Поиск"),
        QStringLiteral("Завершён"), QStringLiteral("Отменён"), QStringLiteral("Неполный"), QStringLiteral("Ошибка")};
    return labels.value(state.completeness) + (state.actuality == 2 ? QStringLiteral(" · Устарел") : QString()) +
        QStringLiteral(" · Строк: %1 · Совпадений: %2 · Источников: %3 · Пропущено: %4")
            .arg(state.rows).arg(state.matches).arg(state.sources).arg(state.skips);
}
} // namespace

/** Вкладка одного набора. QObject lifetime исключает dangling callback после Close. */
class ResultsView final : public QWidget {
  public:
    /** @param sink Ограниченная очередь; @param parent QObject владелец вкладки. */
    ResultsView(NativeEventSink sink, QWidget *parent) : QWidget(parent), sink_(std::move(sink)) {
        auto *layout = new QVBoxLayout(this);
        auto *controls = new QHBoxLayout;
        auto *previous = new QPushButton(QStringLiteral("Предыдущие"), this);
        auto *next = new QPushButton(QStringLiteral("Следующие"), this);
        auto *repeat = new QPushButton(QStringLiteral("Повторить в новый набор"), this);
        repeat->setObjectName(QStringLiteral("results-repeat"));
        auto *exports = new QHBoxLayout;
        for (const auto &item : {std::pair{UE_RESULTS_EXPORT_ALL, QStringLiteral("Экспорт всего набора…")},
                                std::pair{UE_RESULTS_EXPORT_SELECTED, QStringLiteral("Экспорт выбранного…")},
                                std::pair{UE_RESULTS_COPY, QStringLiteral("Копировать")},
                                std::pair{UE_RESULTS_RECOVER, QStringLiteral("Незавершённые экспорты…")}}) {
            auto *button = new QPushButton(item.second, this);
            button->setObjectName(QStringLiteral("results-export-%1").arg(item.first));
            exports->addWidget(button);
            QObject::connect(button, &QPushButton::clicked, this, [this, kind = item.first] { action(kind, 0); });
        }
        exports->addStretch();
        auto *ranges = new QHBoxLayout;
        rangeFirst_ = new QLineEdit(QStringLiteral("1"), this);
        rangeLast_ = new QLineEdit(QStringLiteral("1"), this);
        rangeFirst_->setObjectName(QStringLiteral("results-range-first"));
        rangeLast_->setObjectName(QStringLiteral("results-range-last"));
        ranges->addWidget(new QLabel(QStringLiteral("Диапазон результатов с"), this));
        ranges->addWidget(rangeFirst_); ranges->addWidget(new QLabel(QStringLiteral("по"), this)); ranges->addWidget(rangeLast_);
        for (const auto &item : {std::pair{UE_RESULTS_EXPORT_RANGE,QStringLiteral("Экспорт диапазона…")},std::pair{UE_RESULTS_COPY_RANGE,QStringLiteral("Копировать диапазон")}}) {
            auto *button=new QPushButton(item.second,this);
            button->setObjectName(QStringLiteral("results-export-%1").arg(item.first));ranges->addWidget(button);
            QObject::connect(button,&QPushButton::clicked,this,[this,kind=item.first]{action(kind,0);});
        }
        match_ = new QLineEdit(QStringLiteral("1"), this);
        match_->setObjectName(QStringLiteral("results-match"));
        match_->setPlaceholderText(QStringLiteral("Совпадение в строке"));
        match_->setToolTip(QStringLiteral("Номер совпадения с 1, включая отсутствующие в сокращённом тексте. Enter или двойной щелчок по строке выполняет переход."));
        match_->setMaximumWidth(160);
        auto *number = new QLineEdit(this);
        number->setPlaceholderText(QStringLiteral("Номер результата")); number->setMaximumWidth(170);
        range_ = new QLabel(this); status_ = new QLabel(this);
        controls->addWidget(previous); controls->addWidget(next); controls->addWidget(number);
        controls->addWidget(range_); controls->addWidget(new QLabel(QStringLiteral("Совпадение:"), this)); controls->addWidget(match_); controls->addStretch(); controls->addWidget(repeat);
        layout->addLayout(controls); layout->addLayout(exports);layout->addLayout(ranges); layout->addWidget(status_);
        model_ = new ResultsModel(sink_, this);
        table_ = new QTableView(this); table_->setObjectName(QStringLiteral("results-table"));
        table_->installEventFilter(this);
        table_->setModel(model_); table_->setItemDelegateForColumn(2, new ResultsDelegate(table_));
        table_->setSelectionBehavior(QAbstractItemView::SelectRows);
        table_->setSelectionMode(QAbstractItemView::ExtendedSelection);
        table_->setEditTriggers(QAbstractItemView::NoEditTriggers);
        table_->verticalHeader()->hide(); table_->setColumnWidth(0, 280);
        table_->setColumnWidth(1, table_->fontMetrics().horizontalAdvance(QString::number(std::numeric_limits<uint64_t>::max())) + 24);
        table_->horizontalHeader()->setSectionResizeMode(2, QHeaderView::Stretch);
        installHeaderMemory(table_->horizontalHeader(),QStringLiteral("results-table"));
        layout->addWidget(table_);
        QObject::connect(previous, &QPushButton::clicked, this, [this] { model_->requestWindow(model_->firstRow() > 4096 ? model_->firstRow() - 4096 : 0); });
        QObject::connect(next, &QPushButton::clicked, this, [this] {
            if (model_->state().rows - model_->firstRow() > 4096) model_->requestWindow(model_->firstRow() + 4096);
        });
        QObject::connect(number, &QLineEdit::returnPressed, this, [this, number] {
            bool valid = false; const auto value = number->text().toULongLong(&valid);
            if (valid && value) model_->requestWindow(value - 1);
        });
        QObject::connect(repeat, &QPushButton::clicked, this, [this] { action(UE_RESULTS_REPEAT, 0); });
        QObject::connect(table_, &QTableView::activated, this, [this](const QModelIndex &index) {
            action(UE_RESULTS_NAVIGATE, model_->firstRow() + uint64_t(index.row()));
        });
        QObject::connect(model_, &QAbstractItemModel::modelReset, this, [this] { updateRange(); });
        QObject::connect(model_, &QAbstractItemModel::rowsInserted, this, [this] { updateRange(); });
        options_=new ResultOptions(this,[this](bool context){
            const auto index=table_->currentIndex();
            action(context?UE_RESULTS_NEIGHBOURS:UE_RESULTS_FILTER,context&&index.isValid()?model_->firstRow()+uint64_t(index.row()):0);
        });layout->addWidget(options_);
        retry_.setInterval(25);
        QObject::connect(&retry_, &QTimer::timeout, this, [this] { flushAction(); }); retry_.start();
    }
    /** @param state Проверенная metadata; @return Результат обновления model/status. */
    ue_status applyState(const ResultsState &state) {
        const auto result = model_->applyState(state);
        if (result == UE_OK) { status_->setText(statusText(state)); updateRange(); }
        return result;
    }
    /** @param payload Проверяемая transport page; @return Результат модели. */
    ue_status applyPage(const QByteArray &payload) { return model_->applyPage(payload); }
    /** @param text Проверенный plain UTF-8 preview соседей; не меняет model. */
    void context(const QString &text){options_->context(text);}
    /** @return Точная metadata для проверки close request. */
    const ResultsState &state() const { return model_->state(); }
    /** @param kind Results action; @param row Глобальный ordinal для навигации.
     * Единственный недоставленный action сохраняется до освобождения очереди. */
    void action(uint64_t kind, uint64_t row) {
        if (pending_) return;
        ue_event event{}; event.size = sizeof(event); event.major = UE_ABI_MAJOR;
        event.kind = UE_EVENT_RESULTS; event.document_id = state().id; event.revision = state().generation;
        event.window_generation = state().sequence; event.arg0 = kind; event.arg1 = row;
        if (kind == UE_RESULTS_NAVIGATE) {
            bool valid = false;
            const auto ordinal = match_->text().toULongLong(&valid);
            if (!valid || !ordinal) return;
            event.request_id = ordinal-1;
        }
        if (kind == UE_RESULTS_EXPORT_RANGE || kind == UE_RESULTS_COPY_RANGE) {
            bool a=false,b=false;const auto first=rangeFirst_->text().toULongLong(&a),last=rangeLast_->text().toULongLong(&b);
            if(!a||!b||!first||last<first||last>state().rows)return;
            event.arg1=first-1;event.request_id=last-first+1;
        }
        if (kind == UE_RESULTS_EXPORT_SELECTED || kind == UE_RESULTS_COPY) {
            auto indexes = table_->selectionModel()->selectedRows();
            std::sort(indexes.begin(), indexes.end(), [](const QModelIndex &a, const QModelIndex &b) { return a.row() < b.row(); });
            if (indexes.isEmpty() && kind == UE_RESULTS_EXPORT_SELECTED) return;
            // Qt хранит только текущее окно ≤4096 строк. Все результаты выбирает
            // отдельная кнопка, поэтому этот пакет не растёт с размером набора.
            for (const auto &index : indexes) {
                const auto value = qToLittleEndian(model_->firstRow() + uint64_t(index.row()));
                selected_.append(reinterpret_cast<const char *>(&value), sizeof(value));
            }
        }
        pending_ = event; flushAction();
    }
  protected:
    bool eventFilter(QObject *object, QEvent *event) override {
        if (object == table_ && event->type() == QEvent::KeyPress) {
            const auto *key = static_cast<QKeyEvent *>(event);
            if (key->key() == Qt::Key_Return || key->key() == Qt::Key_Enter) {
                const auto index = table_->currentIndex();
                if (index.isValid())
                    action(UE_RESULTS_NAVIGATE, model_->firstRow() + uint64_t(index.row()));
                return true;
            }
        }
        return QWidget::eventFilter(object, event);
    }
  private:
    /** Widgets/model принадлежат QObject-дереву этой вкладки. */
    ResultsModel *model_;
    /** match_ задаёт uint64 ordinal без ограничения Qt int spin box. */
    QLineEdit *match_;
    /** Диапазон адресует весь uint64 набор, включая строки вне native окна. */
    QLineEdit *rangeFirst_, *rangeLast_;
    QTableView *table_;
    QLabel *range_, *status_;
    ResultOptions *options_;
    NativeEventSink sink_;
    /** Один action и таймер не создают неограниченную UI очередь. */
    std::optional<ue_event> pending_;
    /** Снимок выбранных uint64 IDs до передачи owned payload в очередь. */
    QByteArray selected_;
    QTimer retry_;
    /** Обновляет uint64 range label после готовности окна. */
    void updateRange() {
        range_->setText(model_->rowCount() ? QStringLiteral("%1–%2 из %3").arg(model_->firstRow() + 1)
            .arg(model_->firstRow() + uint64_t(model_->rowCount())).arg(state().rows) : QStringLiteral("Нет результатов"));
    }
    /** Повторяет только недоставленное действие при backpressure. */
    void flushAction() {
        if (!pending_) return;
        auto event = *pending_;
        if (!selected_.isEmpty() && ue_payload_create(reinterpret_cast<const uint8_t *>(selected_.constData()),
                                                      uint64_t(selected_.size()), &event.payload_handle) != UE_OK) return;
        if (sink_(event) == UE_OK) { pending_.reset(); selected_.clear(); }
        else if (event.payload_handle) ue_payload_free(event.payload_handle);
    }
};

ResultsPanel::ResultsPanel(NativeEventSink sink, QWidget *parent)
    : QDockWidget(QStringLiteral("Результаты поиска"), parent), sink_(std::move(sink)) {
    setObjectName(QStringLiteral("search-results-dock"));
    tabs_ = new QTabWidget(this); tabs_->setTabsClosable(true); setWidget(tabs_);
    QObject::connect(tabs_, &QTabWidget::tabCloseRequested, this, [this](int index) {
        auto *view = static_cast<ResultsView *>(tabs_->widget(index));
        if (view) view->action(UE_RESULTS_CLOSE, 0);
    });
    hide();
}
ue_status ResultsPanel::applyState(const QByteArray &payload) {
    ResultsState state;
    const auto decoded = decodeResultsState(payload, state);
    if (decoded != UE_OK) return decoded;
    auto found = sets_.find(state.id);
    const bool created = found == sets_.end();
    if (found == sets_.end()) {
        auto view = std::make_unique<ResultsView>(sink_, tabs_);
        const auto result = view->applyState(state);
        if (result != UE_OK) return result;
        auto *pointer = view.get();
        sets_.emplace(state.id, pointer);
        auto rollback = qScopeGuard([&] { sets_.erase(state.id); });
        tabs_->addTab(pointer, state.title); view.release(); tabs_->setCurrentWidget(pointer);
        rollback.dismiss();
    } else {
        const auto result = found->second->applyState(state);
        if (result != UE_OK) return result;
        tabs_->setTabText(tabs_->indexOf(found->second), state.title);
    }
    if (created) show();
    return UE_OK;
}
ue_status ResultsPanel::applyPage(const QByteArray &payload) {
    if (payload.size() < 48) return UE_INVALID;
    const auto id = qFromLittleEndian<uint64_t>(payload.constData() + 8);
    auto found = sets_.find(id);
    return found == sets_.end() ? UE_STALE_HANDLE : found->second->applyPage(payload);
}
ue_status ResultsPanel::applyContext(const QByteArray &payload){
 if(payload.size()>65536)return UE_INVALID;
 const auto doc=QJsonDocument::fromJson(payload);if(!doc.isObject())return UE_INVALID;
 const auto object=doc.object();bool a=false,b=false;const auto id=object.value("id").toString().toULongLong(&a),generation=object.value("generation").toString().toULongLong(&b);
 const auto it=sets_.find(id);if(!a||!b||it==sets_.end()||it->second->state().generation!=generation)return UE_STALE_HANDLE;
 if(!object.value("text").isString())return UE_INVALID;
 it->second->context(object.value("text").toString());return UE_OK;
}
ue_status ResultsPanel::closeSet(uint64_t id, uint64_t generation) {
    auto found = sets_.find(id);
    if (found == sets_.end() || found->second->state().generation != generation) return UE_STALE_HANDLE;
    auto *view = found->second;
    tabs_->removeTab(tabs_->indexOf(view)); sets_.erase(found); delete view;
    if (sets_.empty()) hide();
    return UE_OK;
}
} // namespace uniedit
