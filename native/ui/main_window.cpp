#include "main_window.h"
#include "view_layout.h"
#include "structure_model.h"
#include "column_ruler.h"
#include "command_bar.h"
#include "line_command_gutter.h"
#include "big_file_view.h"
#include <QVBoxLayout>
#include "browse_navigation.h"
#include <QHBoxLayout>
#include "results_panel.h"
#include "search_transfer.h"
#include "ScintillaEditBase.h"
#include "actions.h"
#include "bridge_internal.h"
#include "dialogs.h"
#include "file_dialog.h"
#include "help.h"
#include "panel_memory.h"
#include <QAction>
#include <QApplication>
#include <QCloseEvent>
#include <QDragEnterEvent>
#include <QDropEvent>
#include <QLabel>
#include <QMenu>
#include <QMenuBar>
#include <QMessageBox>
#include <QMimeData>
#include <QPushButton>
#include <QRegularExpression>
#include <QSignalBlocker>
#include <QStatusBar>
#include <QTabBar>
#include <QStringDecoder>
#include <QTabWidget>
#include <QToolBar>
#include <QtEndian>
#include <limits>

namespace uniedit {
namespace {
/** bit переводит закрытый ID действия в uint64 capability mask. */
uint64_t bit(uint64_t id) { return uint64_t(1) << id; }
/** modifying выделяет действия, требующие права мутации/сохранения текущего документа. */
bool modifying(uint64_t action) {
    return action == UE_ACTION_UNDO || action == UE_ACTION_REDO || action == UE_ACTION_SAVE ||
           action == UE_ACTION_CUT || action == UE_ACTION_PASTE;
}
/** encodings задаёт безопасные названия закрытого enum кодировки; индекс 0 пустой. */
const char *encodings[] = {
    "", "UTF-8", "UTF-16 LE", "UTF-16 BE", "Windows-1251", "Windows-1252", "KOI8-R", "CP866"};
/** endings задаёт безопасные названия enum LF/CRLF/CR для status preview. */
const char *endings[] = {"", "LF", "CRLF", "CR"};
} // namespace
MainWindow::MainWindow(NativeEventSink sink) : sink_(std::move(sink)) {
    setObjectName(QStringLiteral("uniedit-main-window"));
    setWindowTitle(QStringLiteral("UniEdit / 3270"));
    setAcceptDrops(true);
    displayTimer_.setSingleShot(true);
    connect(&displayTimer_, &QTimer::timeout, this, &MainWindow::updateDisplayFonts);
    files_ = new FileDialog(this, sink_);
    dialogs_ = new Dialogs(this, sink_);
    // Запомненные значения панелей передаются в Go для записи в профиль.
    setPanelMemorySink(sink_);
    resize(1100, 760);
    tabs_ = new QTabWidget(this);
    tabs_->setObjectName(QStringLiteral("document-tabs"));
    tabs_->setTabsClosable(true);
    tabs_->setMovable(true);
    tabs_->setDocumentMode(true);
    auto *center = new QWidget(this);
    auto *vertical = new QVBoxLayout(center);
    vertical->setContentsMargins(0,0,0,0); vertical->setSpacing(0);
    ruler_ = new ColumnRuler(tabs_);
    auto *area = new QWidget(center); vertical->addWidget(area,1);
    auto *layout = new QHBoxLayout(area);
    layout->setContentsMargins(0, 0, 0, 0);
    layout->setSpacing(0);
    navigation_ = new BrowseNavigation(center, [this](uint64_t value) {
        return send(UE_ACTION_SEEK, 0, value);
    });
    // Поле строковых команд не занимает отдельную колонку: оно лежит поверх
    // колонки номеров активного вида и ставится туда в своём refresh.
    gutter_=new LineCommandGutter(area,sink_,[this]{return lineFrame();});
    layout->addWidget(tabs_, 1);
    layout->addWidget(navigation_);
    setCentralWidget(center);
    connect(tabs_, &QTabWidget::currentChanged, this, [this] {
        displayTimer_.start();
        refresh();
        if (auto *view = tabs_->currentWidget())
            view->setFocus(Qt::OtherFocusReason);
    });
    connect(tabs_, &QTabWidget::tabCloseRequested, this, [this](int index) {
        auto *widget = tabs_->widget(index);
        if (widget)
            trigger(UE_ACTION_CLOSE_TAB, widget->property("uniedit-view").toULongLong());
    });
    actionRetry_.setInterval(8);
    connect(&actionRetry_, &QTimer::timeout, this, [this] {
        if (send(heldAction_, heldView_, heldArgument_) == UE_BUSY)
            return;
        actionHeld_ = false;
        actionRetry_.stop();
    });
    auto *commandToolbar=addToolBar(QStringLiteral("Командное поле"));
    commandToolbar->setObjectName(QStringLiteral("command-toolbar"));
    command_=new CommandBar(commandToolbar,sink_,[this]{
        ue_request binding{};const auto handle=active();const auto found=views_.find(handle);
        if(found!=views_.end()){binding.view_handle=handle;binding.document_id=found->second.document;binding.expected_revision=found->second.revision;binding.window_generation=found->second.generation;}
        return binding;
    });
    commandToolbar->addWidget(command_);commandToolbar->hide();
    auto *file = menuBar()->addMenu(QStringLiteral("Файл"));
    action(file, UE_ACTION_NEW, QStringLiteral("Новый"), QKeySequence::New);
    action(file, UE_ACTION_OPEN, QStringLiteral("Открыть…"), QKeySequence::Open);
    action(file, UE_ACTION_OPEN_BROWSE, QStringLiteral("Открыть для просмотра…"), QKeySequence(Qt::CTRL | Qt::ALT | Qt::Key_O));
    action(file, UE_ACTION_OPEN_ENCODING, QStringLiteral("Открыть с кодировкой…"), QKeySequence());
    action(file, UE_ACTION_SAVE, QStringLiteral("Сохранить"), QKeySequence::Save);
    action(file, UE_ACTION_SAVE_AS, QStringLiteral("Сохранить как…"), QKeySequence::SaveAs);
    action(file, UE_ACTION_EXPORT_RECOVERY, QStringLiteral("Незавершённые экспорты…"), QKeySequence());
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
    developmentActions(edit);
    action(edit, UE_ACTION_CANCEL, QStringLiteral("Отменить операцию"),
           QKeySequence(Qt::Key_Escape));
    auto *search = menuBar()->addMenu(QStringLiteral("Поиск"));
    action(search, UE_ACTION_FIND, QStringLiteral("Найти…"), QKeySequence::Find);
    // GTK3 задаёт StandardKey::FindNext = Ctrl+G, занятый переходом к строке.
    // F3 согласована с profileKeys Go и Windows; иначе начальный профиль
    // отклоняется из-за конфликта и приложение завершает запуск.
    action(search, UE_ACTION_FIND_NEXT, QStringLiteral("Найти далее"), QKeySequence(Qt::Key_F3));
    action(search, UE_ACTION_FIND_FILES, QStringLiteral("Найти в файлах…"), QKeySequence(Qt::CTRL | Qt::SHIFT | Qt::Key_F));
    action(search, UE_ACTION_REPLACE, QStringLiteral("Заменить…"), QKeySequence::Replace);
    action(search, UE_ACTION_HIGHLIGHT, QStringLiteral("Обновить подсветку"), QKeySequence());
    action(search, UE_ACTION_GOTO_LINE, QStringLiteral("Перейти к строке…"), QKeySequence(Qt::CTRL | Qt::Key_G));
    languageActions();
    auto *filter = menuBar()->addMenu(QStringLiteral("Фильтр"));
    action(filter, UE_ACTION_ONLY, QStringLiteral("Только строки с текстом…"), QKeySequence());
    action(filter, UE_ACTION_CONTEXT, QStringLiteral("Контекст…"), QKeySequence());
    action(filter, UE_ACTION_EXCLUDE, QStringLiteral("Исключить видимые совпадения…"), QKeySequence());
    action(filter, UE_ACTION_RESET_FILTER, QStringLiteral("Сбросить все фильтры"), QKeySequence());
    auto *viewMenu=menuBar()->addMenu(QStringLiteral("Вид"));
    action(viewMenu, UE_ACTION_WRAP, QStringLiteral("Перенос строк по ширине окна"), {})->setCheckable(true);
    action(viewMenu,UE_ACTION_COMMAND,QStringLiteral("Command ===>"),QKeySequence(Qt::Key_F2));
    action(viewMenu,UE_ACTION_PROFILE,QStringLiteral("Настройки редактора…"),{});
    auto *fullScreen = viewMenu->addAction(QStringLiteral("Полноэкранный режим"));
    fullScreen->setObjectName(QStringLiteral("action-full-screen"));
    fullScreen->setCheckable(true); fullScreen->setShortcut(QKeySequence(Qt::Key_F11));
    connect(fullScreen, &QAction::toggled, this, [this](bool enabled) {
        enabled ? showFullScreen() : showNormal();
    });
    action(viewMenu,UE_ACTION_LINE_COMMANDS,QStringLiteral("Строковые команды"),{});
    // JSON, JSON Lines и XML — подменю одного меню «Структура»; действия,
    // общие для форматов, стоят в нём самом, поэтому каждое действие
    // встречается в меню один раз.
    auto *structureMenu=menuBar()->addMenu(QStringLiteral("Структура"));
    jsonActions(structureMenu);
    xmlActions(structureMenu);
    structureMenu->addSeparator();
    action(structureMenu,UE_ACTION_STRUCTURE_CURSOR,QStringLiteral("Узел в позиции курсора"),{});
    action(structureMenu,UE_ACTION_UNFOLD_ALL,QStringLiteral("Раскрыть всё и сбросить фильтры"),{});
    auto *scripts = menuBar()->addMenu(QStringLiteral("Скрипты"));
    action(scripts, UE_ACTION_RUN_SCRIPT, QStringLiteral("Выполнить Lua-скрипт…"), {});
    auto *base64 = scripts->addMenu(QStringLiteral("Base64"));
    action(base64, UE_ACTION_BASE64_ENCODE, QStringLiteral("Кодировать в Base64"), {});
    action(base64, UE_ACTION_BASE64_DECODE, QStringLiteral("Декодировать Base64"), {});
    base64->addSeparator();
    action(base64, UE_ACTION_BASE64_URL_ENCODE, QStringLiteral("Кодировать в Base64 URL-safe"), {});
    action(base64, UE_ACTION_BASE64_URL_DECODE, QStringLiteral("Декодировать Base64 URL-safe"), {});
    auto *browseMenu = menuBar()->addMenu(QStringLiteral("Просмотр"));
    action(browseMenu, UE_ACTION_FOLLOW, QStringLiteral("Наблюдать файл"), QKeySequence());
    action(browseMenu, UE_ACTION_AUTOSCROLL, QStringLiteral("Прокручивать к концу"), QKeySequence());
    action(browseMenu, UE_ACTION_PREPARE_EDIT, QStringLiteral("Подготовить редактирование"), QKeySequence());
    action(browseMenu, UE_ACTION_BUILD_INDEX, QStringLiteral("Построить индекс"), QKeySequence());
    actions_.at(UE_ACTION_FOLLOW)->setCheckable(true);
    actions_.at(UE_ACTION_AUTOSCROLL)->setCheckable(true);
    // Справка выполняется без Go: в actions_ не входит и профилем не переназначается.
    auto *helpMenu = menuBar()->addMenu(QStringLiteral("Справка"));
    auto *help = helpMenu->addAction(QStringLiteral("Справка по текущему месту"));
    help->setObjectName(QStringLiteral("action-help"));
    help->setShortcut(QKeySequence(Qt::Key_F1));
    connect(help, &QAction::triggered, this, [this] { contextHelp(); });
    installHelpKey(this, [this] { contextHelp(); });
    // Журнал открывает Go: путь к нему знает только он.
    action(helpMenu, UE_ACTION_SHOW_LOG, QStringLiteral("Журнал редактора"), {});
#if defined(Q_OS_WIN) && defined(Q_PROCESSOR_X86_64)
    auto *updates = helpMenu->addAction(QStringLiteral("Проверить обновления…"));
    updates->setObjectName(QStringLiteral("action-check-update"));
    connect(updates, &QAction::triggered, this, [this] {
        ue_event event{};
        event.kind = UE_EVENT_CHECK_UPDATE;
        if (sink_(event) != UE_OK)
            QApplication::beep();
    });
#endif
    format_ = new QLabel(this);
    format_->setObjectName(QStringLiteral("document-format"));
    position_ = new QLabel(this);
    position_->setObjectName(QStringLiteral("document-position"));
    mode_ = new QLabel(this);
    mode_->setObjectName(QStringLiteral("document-mode"));
    statusBar()->addPermanentWidget(format_);
    statusBar()->addPermanentWidget(position_);
    statusBar()->addPermanentWidget(mode_);
    results_ = new ResultsPanel(sink_, this);
    structure_=new StructureDock(sink_,this);addDockWidget(Qt::RightDockWidgetArea,structure_);
    query_ = new SearchTransfer(this, sink_);
    addDockWidget(Qt::BottomDockWidgetArea, results_);
    for (const auto &entry:actions_) defaults_[entry.first]=entry.second->shortcut();
    refresh();
}

ue_status MainWindow::results(uint32_t kind, uint64_t arg0, uint64_t arg1, const QByteArray &payload) {
    if (kind == UE_CMD_RESULTS_CLOSE)
        return payload.isEmpty() && arg0 && arg1 ? results_->closeSet(arg0, arg1) : UE_INVALID;
    if (arg0 || arg1) return UE_INVALID;
    if(kind==UE_CMD_RESULT_CONTEXT)return results_->applyContext(payload);
    return kind == UE_CMD_RESULTS_STATE ? results_->applyState(payload) :
           kind == UE_CMD_RESULTS_PAGE ? results_->applyPage(payload) : UE_INVALID;
}

ue_status MainWindow::searchQuery(const ue_request &request, const QByteArray &payload, ue_event &reply) {
    if (request.kind == UE_CMD_SEARCH_DIALOG) {
        if (request.view_handle) {
            const auto found = views_.find(request.view_handle);
            if (found == views_.end() || found->second.document != request.document_id ||
                found->second.revision != request.expected_revision || found->second.generation != request.window_generation)
                return UE_STALE_REVISION;
        } else if (request.document_id || request.expected_revision || request.window_generation) return UE_INVALID;
        if (request.flags == 1) return query_->prefill(request, payload);
        if (request.flags) return UE_INVALID;
        return query_->open(request, payload, active() != 0, !views_.empty());
    }
    if (request.view_handle || request.document_id || request.expected_revision || request.window_generation) return UE_INVALID;
    if (request.kind == UE_CMD_SEARCH_GRANT) return query_->grant(request.arg0, request.arg1, reply);
    if (request.kind == UE_CMD_SEARCH_READ) return query_->read(request.arg0, request.arg1, reply);
    if (request.kind == UE_CMD_REPLACEMENT_READ) return query_->read(request.arg0,request.arg1,reply,true);
    if (request.kind == UE_CMD_SEARCH_RESOLVE) return query_->resolve(request.arg0, request.arg1, payload);
    return UE_INVALID;
}
MainWindow::~MainWindow() {
    // Retained-проекции уже отсутствуют в views_, но остаются дочерними widgets.
    // QWidget удаляет их после разрушения полей MainWindow: их destroyed/updateUi
    // не должны обращаться к уже освобождённой views_.
    for (auto *object : findChildren<QObject *>())
        QObject::disconnect(object, nullptr, this, nullptr);
    for (const auto &entry : views_)
        if (entry.second.widget)
            QObject::disconnect(entry.second.widget, nullptr, this, nullptr);
    QObject::disconnect(tabs_, nullptr, this, nullptr);
}
ue_status MainWindow::dialog(const ue_request &request, const QByteArray &payload) {
    return dialogs_->open(request, payload);
}
void MainWindow::cancelDialog() { dialogs_->cancel(); }
void MainWindow::languageActions() {
    languageMenu_ = menuBar()->addMenu(QStringLiteral("Язык"));
    languageMenu_->setObjectName(QStringLiteral("language-menu"));
    const QString labels[]{QStringLiteral("Автоматически по имени файла"), QStringLiteral("Обычный текст"), QStringLiteral("JSON"), QStringLiteral("XML"), QStringLiteral("C / C++"), QStringLiteral("Go"), QStringLiteral("Python"), QStringLiteral("JavaScript / TypeScript"), QStringLiteral("SQL"), QStringLiteral("Shell / Bash"), QStringLiteral("HTML"), QStringLiteral("CSS"), QStringLiteral("YAML"), QStringLiteral("Markdown"), QStringLiteral("INI"), QStringLiteral("Makefile"), QStringLiteral("Diff / Patch"), QStringLiteral("Rust"), QStringLiteral("Java"), QStringLiteral("C#")};
    for (uint64_t id = 0; id < std::size(labels); ++id) {
        auto *item = languageMenu_->addAction(labels[id]);
        item->setObjectName(QStringLiteral("language-%1").arg(id));
        item->setCheckable(true);
        item->setData(qulonglong(id));
        connect(item, &QAction::triggered, this, [this, id] {
            trigger(UE_ACTION_LANGUAGE, active(), id);
            refresh();
        });
    }
}
QAction *MainWindow::action(QMenu *menu, uint64_t id, const QString &title,
                            const QKeySequence &key) {
    auto *item = menu->addAction(title);
    item->setObjectName(QStringLiteral("action-%1").arg(id));
    item->setShortcut(key);
    actions_.emplace(id, item);
    connect(item, &QAction::triggered, this, [this, id] { trigger(id); });
    return item;
}
void MainWindow::trigger(uint64_t id, ue_handle view, uint64_t argument) {
    // Меню и сочетания используют тот же порядок, что ввод в Editor: Save/Undo
    // не должны обгонять буквы, ожидающие подтверждения предыдущей правки.
    if (id != UE_ACTION_CANCEL) {
        const auto handle = view ? view : active();
        const auto found = views_.find(handle);
        if (found != views_.end())
            if (auto *editor = qobject_cast<ScintillaEditBase *>(found->second.widget.data())) {
                const bool barrier = id == UE_ACTION_SAVE || id == UE_ACTION_SAVE_AS ||
                    id == UE_ACTION_UNDO || id == UE_ACTION_REDO || id == UE_ACTION_CUT ||
                    id == UE_ACTION_COPY || id == UE_ACTION_SELECT_ALL || id == UE_ACTION_WRAP ||
                    (id >= UE_ACTION_RUN_SCRIPT && id <= UE_ACTION_BASE64_URL_DECODE);
                if (queueEditorAction(editor, [this, id, handle, argument] { return send(id, handle, argument); }, barrier))
                    return;
            }
    }
    if (id == UE_ACTION_WRAP) {
        const auto found = views_.find(active());
        actions_.at(id)->setChecked(found != views_.end() && found->second.wrap);
    }
    // Очередь занята Go-командами (общий кредит UE_QUEUE_CAPACITY): действие
    // ждёт кредита, как выбор Dialogs и команда CommandBar, а не теряется без
    // сигнала. Следующее действие до доставки удержанного отклоняется сигналом,
    // чтобы порядок действий пользователя не менялся.
    if (actionHeld_) {
        QApplication::beep();
        return;
    }
    if (send(id, view, argument) != UE_BUSY)
        return;
    heldAction_ = id;
    heldArgument_ = argument;
    heldView_ = view;
    actionHeld_ = true;
    actionRetry_.start();
}
ue_handle MainWindow::active() const {
    const auto *widget = tabs_->currentWidget();
    return widget ? widget->property("uniedit-view").toULongLong() : 0;
}
ue_status MainWindow::send(uint64_t id, ue_handle handle, uint64_t argument) noexcept {
    const auto status = guarded([&]() -> ue_status {
        ue_event event{};
        event.kind = UE_EVENT_ACTION;
        event.arg0 = id;
        event.arg1 = argument;
        // UE_ACTION_SHOW_LOG не относится к вкладке и доступен без документа.
        if (id != UE_ACTION_CLOSE && id != UE_ACTION_NEW && id != UE_ACTION_OPEN && id != UE_ACTION_SHOW_LOG &&
            id != UE_ACTION_OPEN_ENCODING && id != UE_ACTION_OPEN_BROWSE && id != UE_ACTION_EXPORT_RECOVERY && (id != UE_ACTION_CANCEL || active()) &&
            (id != UE_ACTION_FIND_FILES || active()) && (id != UE_ACTION_COMMAND || active()) && (id != UE_ACTION_LINE_COMMANDS || active()) && (id != UE_ACTION_PROFILE || active())) {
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
            } else if (auto *browse = dynamic_cast<BigFileView *>(tab.widget.data())) {
                ue_event snapshot{};
                const auto status = browse->captureWrapped(snapshot);
                if (status != UE_OK) return status;
                event.payload_handle = snapshot.payload_handle;
                event.request_id = snapshot.arg0;
            }
        }
        const auto status = sink_(event);
        if (status != UE_OK && event.payload_handle)
            ue_payload_free(event.payload_handle);
        return status;
    });
    if (status != UE_OK && status != UE_BUSY)
        QApplication::beep();
    return status;
}
void MainWindow::contextHelp() {
    const auto topic = helpTopic(QApplication::focusWidget());
    QString mode;
    const auto found = views_.find(active());
    if (found != views_.end()) {
        mode = found->second.mode;
        if (found->second.readOnly && mode != QStringLiteral("Просмотр"))
            mode += QStringLiteral(", только чтение");
    }
    const auto shortcut = [this](uint64_t id) {
        const auto entry = actions_.find(id);
        return entry == actions_.end() ? QString() : entry->second->shortcut().toString(QKeySequence::NativeText);
    };
    auto *parent = QApplication::activeWindow();
    showHelp(parent ? parent : this, topic, helpText(topic, shortcut, mode));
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
ue_status MainWindow::updateResult(uint64_t status, const QByteArray &payload) {
    QString message;
    QString tag;
    switch (status) {
    case UE_UPDATE_CURRENT:
        message = QStringLiteral("Новых выпусков для вашей версии UniEdit нет.");
        break;
    case UE_UPDATE_UNAVAILABLE:
        message = QStringLiteral("Не удалось проверить обновления в GitHub Releases.");
        break;
    case UE_UPDATE_DOWNLOAD_FAILED:
        message = QStringLiteral("Не удалось скачать или проверить установщик UniEdit. Повторите проверку обновлений.");
        break;
    case UE_UPDATE_AVAILABLE: {
        if (payload.size() > 96)
            return UE_INVALID;
        tag = QString::fromLatin1(payload);
        static const QRegularExpression releaseTag(QStringLiteral(R"(\Av[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?\z)"));
        if (!releaseTag.match(tag).hasMatch())
            return UE_INVALID;
        message = QStringLiteral("Доступен UniEdit %1. После скачивания редактор предложит сохранить изменения и закроется перед запуском установщика.").arg(tag);
        break;
    }
    default:
        return UE_INVALID;
    }
    if (status != UE_UPDATE_AVAILABLE && !payload.isEmpty())
        return UE_INVALID;

    const auto cancel = tag.isEmpty() ? QMessageBox::Close : QMessageBox::Cancel;
    auto *dialog = new QMessageBox(QMessageBox::Information, QStringLiteral("Обновления UniEdit"),
                                  message, cancel, this);
    dialog->button(cancel)->setText(tag.isEmpty() ? QStringLiteral("Закрыть") : QStringLiteral("Отмена"));
    dialog->setObjectName(QStringLiteral("uniedit-update-dialog"));
    dialog->setTextFormat(Qt::PlainText);
    dialog->setAttribute(Qt::WA_DeleteOnClose);
    dialog->setWindowModality(Qt::WindowModal);
    if (!tag.isEmpty()) {
        auto *install = dialog->addButton(QStringLiteral("Скачать и установить"), QMessageBox::AcceptRole);
        install->setObjectName(QStringLiteral("update-install"));
        dialog->setDefaultButton(QMessageBox::Cancel);
        dialog->setEscapeButton(QMessageBox::Cancel);
        connect(install, &QPushButton::clicked, this, [this] {
            ue_event event{};
            event.kind = UE_EVENT_INSTALL_UPDATE;
            if (sink_(event) != UE_OK)
                notice(QStringLiteral("Не удалось начать обновление. Повторите проверку.").toUtf8());
        });
    }
    dialog->show();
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
    if (event->type() == QEvent::Resize)
        displayTimer_.start();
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
    trigger(UE_ACTION_CLOSE);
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
    if (auto *preview = widget->findChild<ScintillaEditBase *>(QStringLiteral("uniedit-browse-wrapped")))
        connect(preview, &ScintillaEditBase::updateUi, this, [this] { refresh(); });
    for (auto *child : widget->findChildren<QWidget *>())
        child->installEventFilter(this);
    connect(widget, &QObject::destroyed, this, [this, handle] { removeView(handle); });
    const int index = tabs_->addTab(widget, QStringLiteral("Без имени"));
    tabs_->setCurrentIndex(index);
    updateDisplayFonts();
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
    const auto *focus = QApplication::focusWidget();
    const bool transferFocus = active && (!focus || focus == tab.widget ||
                                          tab.widget->isAncestorOf(focus));
    tab.widget = widget;
    tab.revision = revision;
    tab.generation = generation;
    if (auto *editor = qobject_cast<ScintillaEditBase *>(widget)) setEditorWrap(editor, tab.wrap);
    else if (auto *browse = dynamic_cast<BigFileView *>(widget)) {
        const auto status = browse->setWrapEnabled(tab.wrap);
        if (status != UE_OK) return status;
    }
    views_.emplace(handle, std::move(tab));
    widget->setProperty("uniedit-view", QVariant::fromValue<qulonglong>(handle));
    widget->installEventFilter(this);
    if (auto *editor = qobject_cast<ScintillaEditBase *>(widget))
        connect(editor, &ScintillaEditBase::updateUi, this, [this] { refresh(); });
    if (auto *preview = widget->findChild<ScintillaEditBase *>(QStringLiteral("uniedit-browse-wrapped")))
        connect(preview, &ScintillaEditBase::updateUi, this, [this] { refresh(); });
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
    updateDisplayFonts();
    refresh();
    // Замена Browse на Editor не должна оставлять клавиатуру у удалённого вида.
    if (transferFocus)
        widget->setFocus(Qt::OtherFocusReason);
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
    if (found != views_.end()) {
        tabs_->setCurrentWidget(found->second.widget);
        found->second.widget->setFocus(Qt::OtherFocusReason);
    }
}
ue_status MainWindow::moveViewBefore(ue_handle handle, ue_handle before) {
    const auto next = views_.find(handle), previous = views_.find(before);
    if (next == views_.end() || previous == views_.end()) return UE_STALE_HANDLE;
    const auto from = tabs_->indexOf(next->second.widget), to = tabs_->indexOf(previous->second.widget);
    if (from < 0 || to < 0) return UE_STALE_HANDLE;
    tabs_->tabBar()->moveTab(from, to);
    return UE_OK;
}
ue_status MainWindow::globalActions(uint64_t capabilities) {
    if (capabilities & ~(bit(UE_ACTION_NEW) | bit(UE_ACTION_OPEN) | bit(UE_ACTION_OPEN_ENCODING) |
                         bit(UE_ACTION_PROFILE) | bit(UE_ACTION_LINE_COMMANDS) | bit(UE_ACTION_COMMAND) | bit(UE_ACTION_CANCEL) | bit(UE_ACTION_OPEN_BROWSE) | bit(UE_ACTION_FIND_FILES) | bit(UE_ACTION_EXPORT_RECOVERY) | bit(UE_ACTION_SHOW_LOG)))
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
                                qFromLittleEndian<quint16>(payload.constData()) != 2 &&
                                qFromLittleEndian<quint16>(payload.constData()) != 3))
        return UE_INVALID;
    const auto *p = reinterpret_cast<const unsigned char *>(payload.constData());
    const auto flags = p[2], encoding = p[3], eol = p[4], mode = p[5];
    if ((flags & ~31) || encoding < 1 || encoding > 7 || eol < 1 || eol > 3 || mode < 1 ||
        mode > 3 || p[6] > 7 || (qFromLittleEndian<quint16>(payload.constData()) == 1 && p[6]) ||
        (qFromLittleEndian<quint16>(payload.constData()) < 3 ? p[7] != 0 : p[7] >= languageMenu_->actions().size()))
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
    allowed |= bit(UE_ACTION_LANGUAGE);
    if (capabilities & ~allowed)
        return UE_INVALID;
    QStringDecoder decoder(QStringDecoder::Utf8);
    const QString title = decoder(payload.sliced(32));
    if (decoder.hasError() || title.contains(QChar(0)))
        return UE_INVALID;
    auto next = found->second;
    next.title = title.isEmpty() ? QStringLiteral("Без имени") : title;
    next.styling = p[6];
    next.language = p[7];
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
        if (found->second.dirty) caption += QStringLiteral(" *");
        if (tabs_->tabText(index) != caption)
            tabs_->setTabText(index, caption);
        tabs_->setTabToolTip(index, QStringLiteral("<qt>") + found->second.title.toHtmlEscaped() +
                                        QStringLiteral("</qt>"));
    }
    refresh();
    return UE_OK;
}
void MainWindow::refresh() {
    const auto rulerTab = views_.find(active());
    const bool editable = rulerTab != views_.end() &&
        rulerTab->second.widget->property("uniedit-projection").toInt() == UE_FULL &&
        (rulerTab->second.capabilities & bit(UE_ACTION_CUT));
    for (auto *action : textActions_) action->setEnabled(editable);
    if (rulerTab != views_.end())
        if (auto *editor = qobject_cast<ScintillaEditBase *>(rulerTab->second.widget.data()))
            setEditorNumberPrefixColumns(editor, gutter_->isVisible() ? 6 : 0);
    if (rulerTab != views_.end())
        if (auto *browse = dynamic_cast<BigFileView *>(rulerTab->second.widget.data()))
            browse->setNumberPrefixColumns(gutter_->isVisible() ? 6 : 0);
    if (rulerTab == views_.end()) ruler_->hide();
    else {
        auto &tab = rulerTab->second;
        auto *area = qobject_cast<QAbstractScrollArea *>(tab.widget.data());
        int inset = 0; uint64_t scroll = 0; QFont font = tab.widget->font();
        if (auto *editor = qobject_cast<ScintillaEditBase *>(tab.widget.data())) {
            for (int i=0;i<5;++i) inset += int(editor->send(SCI_GETMARGINWIDTHN,i));
            inset += int(editor->send(SCI_GETMARGINLEFT));
            scroll = uint64_t(editor->send(SCI_GETXOFFSET));
            font.setPointSizeF(std::max(1.0, editor->send(SCI_STYLEGETSIZEFRACTIONAL,STYLE_DEFAULT) / 100.0 + editor->send(SCI_GETZOOM)));
        } else if (auto *browse = dynamic_cast<BigFileView *>(tab.widget.data())) {
            inset = browse->rulerInset(); scroll = uint64_t(browse->horizontalScrollBar()->value());
            if (auto *editor = browse->wrappedEditor())
                font.setPointSizeF(std::max(1.0, editor->send(SCI_STYLEGETSIZEFRACTIONAL, STYLE_DEFAULT) / 100.0 + editor->send(SCI_GETZOOM)));
        }
        if (displaySettings_.value("ui_match_text").toBool() && QApplication::font().pointSizeF() != font.pointSizeF())
            displayTimer_.start();
        ruler_->presentation(font,inset,scroll,tab.unknownColumns);
        const int height = tab.columns ? ruler_->height() : 0;
        // QTabWidget размещает страницы в QStackedWidget (qtabwidget.cpp,
        // insertTab). Поле раскладки сохраняет начало области текста в (0, 0).
        auto *stack = tab.widget->parentWidget();
        stack->setContentsMargins(0, height, 0, 0);
        const auto point = stack->mapTo(tabs_, QPoint(area->viewport()->x(), 0));
        ruler_->setGeometry(point.x(), point.y(), area->viewport()->width(), ruler_->height());
        ruler_->setVisible(tab.columns);
        ruler_->raise();
    }

    const auto found = views_.find(active());
    const Tab *tab = found == views_.end() ? nullptr : &found->second;
    languageMenu_->setEnabled(tab && (tab->capabilities & bit(UE_ACTION_LANGUAGE)));
    for (auto *item : languageMenu_->actions()) {
        const QSignalBlocker blocker(item);
        item->setChecked(tab && item->data().toUInt() == tab->language);
    }
    actions_.at(UE_ACTION_WRAP)->setChecked(tab && tab->wrap);
    navigation_->metrics(active(), tab ? tab->total : 0, tab ? tab->offset : 0,
                         tab ? tab->normalized : 0, tab && tab->globalScroll);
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
    {
        const QSignalBlocker follow(actions_.at(UE_ACTION_FOLLOW));
        const QSignalBlocker scroll(actions_.at(UE_ACTION_AUTOSCROLL));
        actions_.at(UE_ACTION_FOLLOW)->setChecked(tab && tab->follow);
        actions_.at(UE_ACTION_AUTOSCROLL)->setChecked(tab && tab->autoscroll);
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
                             styles[tab->styling] + (tab->browseStatus.isEmpty() ? QString() : QStringLiteral(" • ") + tab->browseStatus)
                       : QString());
    setWindowTitle(tab ? tab->title + (tab->dirty ? QStringLiteral(" *") : QString()) +
                             QStringLiteral(" — UniEdit")
                       : QStringLiteral("UniEdit"));
}
} // namespace uniedit

namespace uniedit {
ue_status MainWindow::navigation(const ue_request &request, const QByteArray &payload) {
    const auto found = views_.find(request.view_handle);
    if (found == views_.end()) return UE_STALE_HANDLE;
    auto &tab = found->second;
    if (request.document_id != tab.document || request.expected_revision != tab.revision ||
        request.window_generation != tab.generation) return UE_STALE_REVISION;
    if (payload.size() != 8 || request.flags > 1 || request.arg1 > request.arg0) return UE_INVALID;
    const auto value = qFromLittleEndian<quint64>(payload.constData());
    if (value > BrowseNavigation::Scale) return UE_INVALID;
    tab.total = request.arg0; tab.offset = request.arg1; tab.normalized = value;
    tab.globalScroll = request.flags != 0;
    refresh();
    return UE_OK;
}
} // namespace uniedit

namespace uniedit {
ue_status MainWindow::browseState(const ue_request &request, const QByteArray &payload) {
    const auto found = views_.find(request.view_handle);
    if (found == views_.end()) return UE_STALE_HANDLE;
    auto &tab = found->second;
    if (request.document_id != tab.document || request.expected_revision != tab.revision ||
        request.window_generation != tab.generation) return UE_STALE_REVISION;
    if (request.arg0 & ~uint64_t(3) || request.arg1 || request.flags) return UE_INVALID;
    QStringDecoder decoder(QStringDecoder::Utf8);
    const QString status = decoder(payload);
    if (decoder.hasError() || status.contains(QChar(0))) return UE_INVALID;
    tab.follow = request.arg0 & 1; tab.autoscroll = request.arg0 & 2; tab.browseStatus = status;
    tab.widget->setProperty("uniedit-autoscroll", tab.autoscroll);
    refresh();
    return UE_OK;
}
} // namespace uniedit

namespace uniedit {
ue_status MainWindow::columns(const ue_request &request) {
 if(request.arg0>1||request.arg1>1||request.flags||request.payload_handle)return UE_INVALID;
 const auto found=views_.find(request.view_handle);if(found==views_.end())return UE_STALE_HANDLE;
 auto &tab=found->second;
 if(tab.document!=request.document_id||tab.revision!=request.expected_revision||tab.generation!=request.window_generation)return UE_STALE_REVISION;
 tab.columns=request.arg0;tab.unknownColumns=request.arg1;refresh();return UE_OK;
}
}

namespace uniedit {
ue_status MainWindow::command(const ue_request &request,const QByteArray &payload,ue_event &reply){return command_->execute(request,payload,reply);}
}

namespace uniedit {
ue_status MainWindow::structure(uint32_t kind,const QByteArray &payload){if(kind==UE_CMD_STRUCTURE_CLEAR){if(!payload.isEmpty())return UE_INVALID;structure_->clear();return UE_OK;}return structure_->apply(payload);}
}
