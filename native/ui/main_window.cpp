#include "main_window.h"
#include "ScintillaEditBase.h"
#include "actions.h"
#include "bridge_internal.h"
#include "dialogs.h"
#include "file_dialog.h"
#include <QAction>
#include <QApplication>
#include <QCloseEvent>
#include <QDragEnterEvent>
#include <QDropEvent>
#include <QLabel>
#include <QMenu>
#include <QMenuBar>
#include <QMimeData>
#include <QSignalBlocker>
#include <QStatusBar>
#include <QStringDecoder>
#include <QTabWidget>
#include <QToolBar>
#include <QtEndian>
#include <limits>

namespace uniedit {
namespace {
uint64_t bit(uint64_t id) { return uint64_t(1) << id; }
bool modifying(uint64_t action) {
    return action == UE_ACTION_UNDO || action == UE_ACTION_REDO || action == UE_ACTION_SAVE ||
           action == UE_ACTION_CUT || action == UE_ACTION_PASTE;
}
const char *encodings[] = {
    "", "UTF-8", "UTF-16 LE", "UTF-16 BE", "Windows-1251", "Windows-1252", "KOI8-R", "CP866"};
const char *endings[] = {"", "LF", "CRLF", "CR"};
} // namespace
MainWindow::MainWindow(NativeEventSink sink) : sink_(std::move(sink)) {
    setObjectName(QStringLiteral("uniedit-main-window"));
    setWindowTitle(QStringLiteral("UniEdit"));
    setAcceptDrops(true);
    files_ = new FileDialog(this, sink_);
    dialogs_ = new Dialogs(this, sink_);
    resize(1100, 760);
    tabs_ = new QTabWidget(this);
    tabs_->setObjectName(QStringLiteral("document-tabs"));
    tabs_->setTabsClosable(true);
    tabs_->setMovable(true);
    tabs_->setDocumentMode(true);
    setCentralWidget(tabs_);
    connect(tabs_, &QTabWidget::currentChanged, this, [this] { refresh(); });
    connect(tabs_, &QTabWidget::tabCloseRequested, this, [this](int index) {
        auto *widget = tabs_->widget(index);
        if (widget)
            send(UE_ACTION_CLOSE_TAB, widget->property("uniedit-view").toULongLong());
    });
    auto *file = menuBar()->addMenu(QStringLiteral("Файл"));
    action(file, UE_ACTION_NEW, QStringLiteral("Новый"), QKeySequence::New);
    action(file, UE_ACTION_OPEN, QStringLiteral("Открыть…"), QKeySequence::Open);
    action(file, UE_ACTION_OPEN_ENCODING, QStringLiteral("Открыть с кодировкой…"), QKeySequence());
    action(file, UE_ACTION_SAVE, QStringLiteral("Сохранить"), QKeySequence::Save);
    action(file, UE_ACTION_SAVE_AS, QStringLiteral("Сохранить как…"), QKeySequence::SaveAs);
    file->addSeparator();
    action(file, UE_ACTION_CLOSE_TAB, QStringLiteral("Закрыть вкладку"), QKeySequence::Close);
    action(file, UE_ACTION_CLOSE, QStringLiteral("Выход"), QKeySequence::Quit);
    auto *edit = menuBar()->addMenu(QStringLiteral("Правка"));
    action(edit, UE_ACTION_UNDO, QStringLiteral("Отменить"), QKeySequence::Undo);
    action(edit, UE_ACTION_REDO, QStringLiteral("Повторить"), QKeySequence::Redo);
    edit->addSeparator();
    action(edit, UE_ACTION_CUT, QStringLiteral("Вырезать"), QKeySequence::Cut);
    action(edit, UE_ACTION_COPY, QStringLiteral("Копировать"), QKeySequence::Copy);
    action(edit, UE_ACTION_PASTE, QStringLiteral("Вставить"), QKeySequence::Paste);
    action(edit, UE_ACTION_SELECT_ALL, QStringLiteral("Выделить всё"), QKeySequence::SelectAll);
    action(edit, UE_ACTION_CANCEL, QStringLiteral("Отменить операцию"),
           QKeySequence(Qt::Key_Escape));
    auto *search = menuBar()->addMenu(QStringLiteral("Поиск"));
    action(search, UE_ACTION_FIND, QStringLiteral("Найти…"), QKeySequence::Find);
    action(search, UE_ACTION_FIND_NEXT, QStringLiteral("Найти далее"), QKeySequence::FindNext);
    action(search, UE_ACTION_REPLACE, QStringLiteral("Заменить…"), QKeySequence::Replace);
    action(search, UE_ACTION_HIGHLIGHT, QStringLiteral("Обновить подсветку"), QKeySequence());
    auto *toolbar = addToolBar(QStringLiteral("Основные действия"));
    toolbar->setObjectName(QStringLiteral("main-toolbar"));
    for (auto id : {UE_ACTION_NEW, UE_ACTION_OPEN, UE_ACTION_SAVE, UE_ACTION_UNDO, UE_ACTION_REDO,
                    UE_ACTION_FIND})
        toolbar->addAction(actions_.at(id));
    format_ = new QLabel(this);
    format_->setObjectName(QStringLiteral("document-format"));
    position_ = new QLabel(this);
    position_->setObjectName(QStringLiteral("document-position"));
    mode_ = new QLabel(this);
    mode_->setObjectName(QStringLiteral("document-mode"));
    statusBar()->addPermanentWidget(format_);
    statusBar()->addPermanentWidget(position_);
    statusBar()->addPermanentWidget(mode_);
    refresh();
}
MainWindow::~MainWindow() {
    for (const auto &entry : views_)
        if (entry.second.widget)
            QObject::disconnect(entry.second.widget, nullptr, this, nullptr);
    QObject::disconnect(tabs_, nullptr, this, nullptr);
}
ue_status MainWindow::dialog(const ue_request &request, const QByteArray &payload) {
    return dialogs_->open(request, payload);
}
void MainWindow::cancelDialog() { dialogs_->cancel(); }
QAction *MainWindow::action(QMenu *menu, uint64_t id, const QString &title,
                            const QKeySequence &key) {
    auto *item = menu->addAction(title);
    item->setObjectName(QStringLiteral("action-%1").arg(id));
    item->setShortcut(key);
    actions_.emplace(id, item);
    connect(item, &QAction::triggered, this, [this, id] { send(id); });
    return item;
}
ue_handle MainWindow::active() const {
    const auto *widget = tabs_->currentWidget();
    return widget ? widget->property("uniedit-view").toULongLong() : 0;
}
void MainWindow::send(uint64_t id, ue_handle handle) noexcept {
    const auto status = guarded([&]() -> ue_status {
        ue_event event{};
        event.kind = UE_EVENT_ACTION;
        event.arg0 = id;
        if (id != UE_ACTION_CLOSE && id != UE_ACTION_NEW && id != UE_ACTION_OPEN &&
            id != UE_ACTION_OPEN_ENCODING && (id != UE_ACTION_CANCEL || active())) {
            if (!handle)
                handle = active();
            const auto found = views_.find(handle);
            if (found == views_.end())
                return UE_STALE_HANDLE;
            const auto &tab = found->second;
            event.view_handle = handle;
            event.document_id = tab.document;
            event.revision = tab.revision;
            event.window_generation = tab.generation;
            event.request_id = tab.widget->property("uniedit-selection-serial").toULongLong();
            if (auto *editor = qobject_cast<ScintillaEditBase *>(tab.widget.data())) {
                const auto status = captureEditorState(editor, event.payload_handle);
                if (status != UE_OK)
                    return status;
            }
        }
        const auto status = sink_(event);
        if (status != UE_OK && event.payload_handle)
            ue_payload_free(event.payload_handle);
        return status;
    });
    if (status != UE_OK)
        QApplication::beep();
}
ue_status MainWindow::openDialog() { return files_->open(); }
ue_status MainWindow::openPathDone(uint64_t token) { return files_->acknowledge(token); }
ue_status MainWindow::cancelOpen() {
    files_->cancel();
    return UE_OK;
}
ue_status MainWindow::notice(const QByteArray &payload) {
    QStringDecoder decoder(QStringDecoder::Utf8);
    const QString message = decoder(payload);
    if (decoder.hasError() || message.contains(QChar(0)))
        return UE_INVALID;
    statusBar()->showMessage(message);
    return UE_OK;
}
void MainWindow::dragEnterEvent(QDragEnterEvent *event) {
    if (!(global_ & bit(UE_ACTION_OPEN)) || !files_->ready() || !event->mimeData()->hasUrls()) {
        event->ignore();
        return;
    }
    const auto urls = event->mimeData()->urls();
    if (urls.isEmpty()) {
        event->ignore();
        return;
    }
    for (const auto &url : urls)
        if (!FileDialog::local(url)) {
            event->ignore();
            return;
        }
    event->setDropAction(Qt::CopyAction);
    event->accept();
}
void MainWindow::dragMoveEvent(QDragMoveEvent *event) {
    if (!(global_ & bit(UE_ACTION_OPEN)) || !files_->ready() || !event->mimeData()->hasUrls()) {
        event->ignore();
        return;
    }
    const auto urls = event->mimeData()->urls();
    if (urls.isEmpty()) {
        event->ignore();
        return;
    }
    for (const auto &url : urls)
        if (!FileDialog::local(url)) {
            event->ignore();
            return;
        }
    event->setDropAction(Qt::CopyAction);
    event->accept();
}
void MainWindow::dropEvent(QDropEvent *event) {
    if (!(global_ & bit(UE_ACTION_OPEN)) || !files_->ready() || !event->mimeData()->hasUrls()) {
        event->ignore();
        return;
    }
    QStringList paths;
    for (const auto &url : event->mimeData()->urls()) {
        if (!FileDialog::local(url)) {
            event->ignore();
            return;
        }
        paths.append(url.toLocalFile());
    }
    if (paths.isEmpty() || files_->enqueue(std::move(paths)) != UE_OK) {
        event->ignore();
        return;
    }
    event->setDropAction(Qt::CopyAction);
    event->accept();
}
bool MainWindow::eventFilter(QObject *watched, QEvent *event) {
    if (event->type() == QEvent::DragEnter) {
        auto *drag = static_cast<QDragEnterEvent *>(event);
        if (drag->mimeData()->hasUrls()) {
            dragEnterEvent(drag);
            return true;
        }
    } else if (event->type() == QEvent::DragMove) {
        auto *drag = static_cast<QDragMoveEvent *>(event);
        if (drag->mimeData()->hasUrls()) {
            dragMoveEvent(drag);
            return true;
        }
    } else if (event->type() == QEvent::Drop) {
        auto *drop = static_cast<QDropEvent *>(event);
        if (drop->mimeData()->hasUrls()) {
            dropEvent(drop);
            return true;
        }
    }
    return QMainWindow::eventFilter(watched, event);
}
void MainWindow::closeEvent(QCloseEvent *event) {
    send(UE_ACTION_CLOSE);
    event->ignore();
}
ue_status MainWindow::addView(ue_handle handle, uint64_t document, uint64_t revision,
                              uint64_t generation, QWidget *widget) {
    if (!handle || !document || !revision || !generation || !widget)
        return UE_INVALID;
    auto found = views_.find(handle);
    if (found != views_.end())
        return found->second.widget == widget && found->second.document == document
                   ? UE_OK
                   : UE_STALE_HANDLE;
    if (tabs_->count() == std::numeric_limits<int>::max())
        return UE_RESOURCE;
    Tab tab;
    tab.widget = widget;
    tab.document = document;
    tab.revision = revision;
    tab.generation = generation;
    tab.title = QStringLiteral("Без имени");
    views_.emplace(handle, std::move(tab));
    widget->setProperty("uniedit-view", QVariant::fromValue<qulonglong>(handle));
    widget->installEventFilter(this);
    if (auto *editor = qobject_cast<ScintillaEditBase *>(widget))
        connect(editor, &ScintillaEditBase::updateUi, this, [this] { refresh(); });
    for (auto *child : widget->findChildren<QWidget *>())
        child->installEventFilter(this);
    connect(widget, &QObject::destroyed, this, [this, handle] { removeView(handle); });
    const int index = tabs_->addTab(widget, QStringLiteral("Без имени"));
    tabs_->setCurrentIndex(index);
    refresh();
    return UE_OK;
}
void MainWindow::removeView(ue_handle handle) {
    const auto found = views_.find(handle);
    if (found == views_.end())
        return;
    const int index = tabs_->indexOf(found->second.widget);
    views_.erase(found);
    if (index >= 0)
        tabs_->removeTab(index);
    refresh();
}
ue_status MainWindow::replaceView(ue_handle oldHandle, ue_handle handle, uint64_t document,
                                  uint64_t revision, uint64_t generation, QWidget *widget) {
    const auto found = views_.find(oldHandle);
    if (found == views_.end() || found->second.document != document || views_.count(handle))
        return UE_STALE_HANDLE;
    if (!handle || !revision || !generation || !widget)
        return UE_INVALID;
    // tab переносит только UI metadata; blocker скрывает промежуточные сигналы.
    Tab tab = found->second;
    const int index = tabs_->indexOf(tab.widget);
    if (index < 0)
        return UE_STALE_HANDLE;
    auto *current = tabs_->currentWidget();
    const bool active = current == tab.widget;
    tab.widget = widget;
    tab.revision = revision;
    tab.generation = generation;
    views_.emplace(handle, std::move(tab));
    widget->setProperty("uniedit-view", QVariant::fromValue<qulonglong>(handle));
    widget->installEventFilter(this);
    if (auto *editor = qobject_cast<ScintillaEditBase *>(widget))
        connect(editor, &ScintillaEditBase::updateUi, this, [this] { refresh(); });
    for (auto *child : widget->findChildren<QWidget *>())
        child->installEventFilter(this);
    connect(widget, &QObject::destroyed, this, [this, handle] { removeView(handle); });
    {
        QSignalBlocker blocker(tabs_);
        const auto title = tabs_->tabText(index);
        tabs_->insertTab(index, widget, title);
        tabs_->removeTab(index + 1);
        if (active)
            tabs_->setCurrentWidget(widget);
        else if (current)
            tabs_->setCurrentWidget(current);
    }
    views_.erase(oldHandle);
    refresh();
    return UE_OK;
}
void MainWindow::bindView(ue_handle handle, uint64_t revision, uint64_t generation) {
    const auto found = views_.find(handle);
    if (found == views_.end())
        return;
    found->second.revision = revision;
    found->second.generation = generation;
}
void MainWindow::activateView(ue_handle handle) {
    const auto found = views_.find(handle);
    if (found != views_.end())
        tabs_->setCurrentWidget(found->second.widget);
}
ue_status MainWindow::globalActions(uint64_t capabilities) {
    if (capabilities & ~(bit(UE_ACTION_NEW) | bit(UE_ACTION_OPEN) | bit(UE_ACTION_OPEN_ENCODING) |
                         bit(UE_ACTION_CANCEL)))
        return UE_INVALID;
    global_ = capabilities;
    refresh();
    return UE_OK;
}
ue_status MainWindow::applyState(ue_handle handle, uint64_t capabilities,
                                 const QByteArray &payload) {
    const auto found = views_.find(handle);
    if (found == views_.end())
        return UE_STALE_HANDLE;
    if (payload.size() < 32 || (qFromLittleEndian<quint16>(payload.constData()) != 1 &&
                                qFromLittleEndian<quint16>(payload.constData()) != 2))
        return UE_INVALID;
    const auto *p = reinterpret_cast<const unsigned char *>(payload.constData());
    const auto flags = p[2], encoding = p[3], eol = p[4], mode = p[5];
    if ((flags & ~31) || encoding < 1 || encoding > 7 || eol < 1 || eol > 3 || mode < 1 ||
        mode > 3 || p[6] > 7 || (qFromLittleEndian<quint16>(payload.constData()) == 1 && p[6]) ||
        p[7])
        return UE_INVALID;
    if (((flags & 16) && encoding > 3) || ((encoding == 2 || encoding == 3) && !(flags & 16)) ||
        (mode == 1 && !(flags & 2)))
        return UE_INVALID;
    for (int i = 24; i < 32; i++)
        if (p[i])
            return UE_INVALID;
    const uint64_t line = qFromLittleEndian<quint64>(p + 8),
                   column = qFromLittleEndian<quint64>(p + 16);
    if (((flags & 4) ? line == 0 : line != 0) || ((flags & 8) ? column == 0 : column != 0))
        return UE_INVALID;
    uint64_t allowed = 0;
    for (const auto &entry : actions_)
        if (entry.first != UE_ACTION_NEW && entry.first != UE_ACTION_OPEN &&
            entry.first != UE_ACTION_CLOSE)
            allowed |= bit(entry.first);
    if (capabilities & ~allowed)
        return UE_INVALID;
    QStringDecoder decoder(QStringDecoder::Utf8);
    const QString title = decoder(payload.sliced(32));
    if (decoder.hasError() || title.contains(QChar(0)))
        return UE_INVALID;
    auto next = found->second;
    next.title = title.isEmpty() ? QStringLiteral("Без имени") : title;
    next.styling = p[6];
    next.nativePosition = mode == 2 && !(flags & (4 | 8));
    next.dirty = flags & 1;
    next.readOnly = flags & 2;
    next.capabilities = capabilities;
    next.encoding = QString::fromLatin1(encodings[encoding]) +
                    ((flags & 16) ? QStringLiteral(" BOM") : QString());
    next.eol = QString::fromLatin1(endings[eol]);
    next.position = QStringLiteral("Стр.: %1  Стлб.: %2")
                        .arg((flags & 4) ? QString::number(line) : QStringLiteral("?"),
                             (flags & 8) ? QString::number(column) : QStringLiteral("?"));
    next.mode = mode == 1   ? QStringLiteral("Просмотр")
                : mode == 2 ? QStringLiteral("Полный буфер")
                            : QStringLiteral("Рабочее окно");
    found->second = std::move(next);
    const int index = tabs_->indexOf(found->second.widget);
    if (index >= 0) {
        auto caption = found->second.title;
        caption.replace(QStringLiteral("&"), QStringLiteral("&&"));
        tabs_->setTabText(index,
                          caption + (found->second.dirty ? QStringLiteral(" *") : QString()));
        tabs_->setTabToolTip(index, QStringLiteral("<qt>") + found->second.title.toHtmlEscaped() +
                                        QStringLiteral("</qt>"));
    }
    refresh();
    return UE_OK;
}
void MainWindow::refresh() {
    const auto found = views_.find(active());
    const Tab *tab = found == views_.end() ? nullptr : &found->second;
    for (const auto &entry : actions_) {
        const auto id = entry.first;
        bool enabled =
            id == UE_ACTION_CLOSE || (global_ & bit(id)) || (tab && (tab->capabilities & bit(id)));
        if (tab && tab->readOnly && modifying(id))
            enabled = false;
        entry.second->setEnabled(enabled);
    }
    format_->setText(tab ? tab->encoding + QStringLiteral("  ") + tab->eol : QString());
    position_->setText(tab ? tab->position : QString());
    if (tab && tab->nativePosition) {
        if (auto *editor = qobject_cast<ScintillaEditBase *>(tab->widget.data())) {
            const auto caret = editor->send(SCI_GETCURRENTPOS);
            position_->setText(QStringLiteral("Стр.: %1  Стлб.: %2")
                                   .arg(qulonglong(editor->send(SCI_LINEFROMPOSITION, caret) + 1))
                                   .arg(qulonglong(editor->send(SCI_GETCOLUMN, caret) + 1)));
        }
    }
    const QString styles[]{QString(),
                           QStringLiteral(" • Подсветка: подготовка"),
                           QStringLiteral(" • Подсветка: готова"),
                           QStringLiteral(" • Цвет выключен: память"),
                           QStringLiteral(" • Цвет выключен: медленный лексер"),
                           QStringLiteral(" • Цвет выключен: ошибка лексера"),
                           QStringLiteral(" • Цвет выключен: ошибка кэша"),
                           QStringLiteral(" • Цвет выключен: worker недоступен")};
    mode_->setText(tab ? tab->mode +
                             (tab->readOnly ? QStringLiteral(" • Только чтение") : QString()) +
                             styles[tab->styling]
                       : QString());
    setWindowTitle(tab ? tab->title + (tab->dirty ? QStringLiteral(" *") : QString()) +
                             QStringLiteral(" — UniEdit")
                       : QStringLiteral("UniEdit"));
}
} // namespace uniedit
