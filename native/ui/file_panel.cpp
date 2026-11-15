#include "file_panel.h"
#include <QPushButton>
#include "file_dialog.h"
#include "panel_memory.h"
#include <QCheckBox>
#include <QDateTime>
#include <QDir>
#include <QFile>
#include <QFileInfo>
#include <QFileSystemModel>
#include <QGridLayout>
#include <QHBoxLayout>
#include <QHeaderView>
#include <QSortFilterProxyModel>
#include <QCollator>
#include <QKeySequence>
#include <QLabel>
#include <QLineEdit>
#include <QRegularExpression>
#include <QResizeEvent>
#include <QScrollBar>
#include <QShortcut>
#include <QTreeView>
#include <QUrl>

namespace uniedit {
namespace {
/** Ширина одной колонки экрана 3270 в пикселях шрифта виджета. */
int column(const QWidget *widget) { return QFontMetrics(widget->font()).horizontalAdvance(QLatin1Char('M')); }

/** Столбцы QFileSystemModel. */
enum Column { Name = 0, Size = 1, Type = 2, Modified = 3 };

/** Путь допустим для результата и для корня модели: локальный, без UNC, URI и \\?\. */
bool local(const QString &path) { return FileDialog::local(QUrl::fromLocalFile(path)); }

/** Строки списка по макетам 1–3: заголовки на русском, «<КАТАЛОГ>» вместо размера
 * каталога, размер с разделением разрядов, дата yyyy-MM-dd HH:mm, без значков. */
class FileListModel final : public QSortFilterProxyModel {
  public:
    explicit FileListModel(QObject *parent) : QSortFilterProxyModel(parent) {
        collator_.setNumericMode(true);
        collator_.setCaseSensitivity(Qt::CaseInsensitive);
    }
    QVariant headerData(int section, Qt::Orientation orientation, int role) const override {
        if (orientation == Qt::Horizontal && role == Qt::DisplayRole) {
            switch (section) {
            case Name: return QStringLiteral("Имя");
            case Size: return QStringLiteral("Размер");
            case Modified: return QStringLiteral("Изменён");
            default: break;
            }
        }
        return QSortFilterProxyModel::headerData(section, orientation, role);
    }
    QVariant data(const QModelIndex &index, int role) const override {
        if (role == Qt::DecorationRole)
            return {};
        const auto *files = static_cast<const QFileSystemModel *>(sourceModel());
        const QModelIndex source = mapToSource(index);
        if (index.column() == Size && role == Qt::TextAlignmentRole)
            return QVariant::fromValue(Qt::Alignment((files->isDir(source) ? Qt::AlignLeft : Qt::AlignRight) | Qt::AlignVCenter));
        if (role != Qt::DisplayRole)
            return QSortFilterProxyModel::data(index, role);
        if (index.column() == Size) {
            if (files->isDir(source))
                return QStringLiteral("<КАТАЛОГ>");
            QString size = QString::number(files->size(source));
            for (qsizetype at = size.size() - 3; at > 0; at -= 3)
                size.insert(at, QLatin1Char(' '));
            return size;
        }
        if (index.column() == Modified)
            return files->fileName(source) == QStringLiteral("..")
                       ? QString()
                       : files->lastModified(source).toString(QStringLiteral("yyyy-MM-dd HH:mm"));
        return QSortFilterProxyModel::data(index, role);
    }
  protected:
    bool lessThan(const QModelIndex &left, const QModelIndex &right) const override {
        const auto *files = static_cast<const QFileSystemModel *>(sourceModel());
        if (left.column() == Name || left.column() == Size) {
            const bool a = files->isDir(left), b = files->isDir(right);
            if (a != b) return a;
        }
        if (left.column() == Size) {
            const auto a = files->size(left), b = files->size(right);
            if (a != b) return a < b;
        }
        if (left.column() == Modified) {
            const auto a = files->lastModified(left), b = files->lastModified(right);
            if (a != b) return a < b;
        }
        if (left.column() == Type) {
            const auto comparison = collator_.compare(files->type(left), files->type(right));
            if (comparison) return comparison < 0;
        }
        return collator_.compare(files->fileName(left), files->fileName(right)) < 0;
    }
  private:
    QCollator collator_;
};
} // namespace

FilePanel::FilePanel(QWidget *parent, Mode mode, const QString &title, const QString &start)
    : IspfPanel(parent, title), mode_(mode) {
    files_ = new QFileSystemModel(this);
    files_->setReadOnly(true);
    files_->setResolveSymlinks(false);
    // Без поставщика значков фоновый поток не запрашивает у ОС значки, которых список не выводит.
    files_->setIconProvider(nullptr);
    // Файлы, не подходящие под маску, скрываются, а не показываются недоступными.
    files_->setNameFilterDisables(false);
    const QDir::Filters filters = QDir::AllDirs | QDir::NoDot | (mode == Mode::Directory ? QDir::Filters() : QDir::Filters(QDir::Files));
    files_->setFilter(filters);
    list_ = new FileListModel(this);
    list_->setSourceModel(files_);

    directory_ = field(QStringLiteral("Каталог . . ."), "file-directory");
    auto *hidden = flag(mode == Mode::Directory ? QStringLiteral("Показывать скрытые каталоги")
                                                : QStringLiteral("Показывать скрытые файлы"),
                        "file-hidden");
    connect(hidden, &QCheckBox::toggled, this, [this, filters](bool on) { files_->setFilter(on ? filters | QDir::Hidden : filters); });
    QString hint;
    if (mode == Mode::Directory) {
        body()->addWidget(hidden, body()->rowCount(), 1);
        hint = QStringLiteral("Enter входит в каталог, выбранный в списке. F6 выбирает выделенный каталог, без выделения — каталог из поля «Каталог».");
    } else {
        name_ = field(QStringLiteral("Имя файла . ."), "file-name");
        auto *mask = field(QStringLiteral("Маска . . . ."), "file-mask");
        connect(mask, &QLineEdit::textChanged, this, [this](const QString &text) {
            QStringList masks;
            for (const auto &part : text.split(QLatin1Char(';')))
                if (!part.trimmed().isEmpty())
                    masks << part.trimmed();
            files_->setNameFilters(masks);
        });
        mask->setText(QStringLiteral("*"));
        // Маска запоминается вместе с флажком скрытых файлов.
        mask->setProperty("uniedit-remember", true);
        mask->setMaximumWidth(22 * column(this));
        // Маска и флажок скрытых файлов занимают одну строку, как в макетах 1 и 2.
        const int row = body()->rowCount() - 1;
        body()->removeWidget(mask);
        auto *line = new QHBoxLayout;
        line->setSpacing(2 * column(this));
        line->addWidget(mask);
        line->addWidget(hidden);
        line->addStretch();
        body()->addLayout(line, row, 1);
        hint = mode == Mode::Open ? QStringLiteral("Выделение: щелчок, Ctrl+щелчок, Shift+стрелки. Enter открывает имена из поля «Имя файла», а при пустом поле — выделенные файлы.")
                                  : QStringLiteral("Щелчок по файлу переносит его имя в поле «Имя файла». Enter сохраняет это имя; на каталоге в списке — входит в него.");
    }
    hint += QStringLiteral(" После изменения поля «Каталог» Enter сначала переходит в него. Backspace в полях удаляет символ, в списке — поднимается вверх.");
    const int row = body()->rowCount();
    // Пустая строка между полями и подсказкой, как в макетах.
    body()->setRowMinimumHeight(row, fontMetrics().height());
    auto *note = new QLabel(hint, this);
    note->setObjectName(QStringLiteral("file-key-hint"));
    note->setProperty("ispf", QStringLiteral("text"));
    note->setTextFormat(Qt::PlainText);
    note->setWordWrap(true);
    body()->addWidget(note, row + 1, 0, 1, 2);

    view_ = new QTreeView(this);
    view_->setObjectName(QStringLiteral("file-list"));
    view_->setModel(list_);
    view_->setRootIsDecorated(false);
    view_->setItemsExpandable(false);
    view_->setExpandsOnDoubleClick(false);
    view_->setUniformRowHeights(true);
    view_->setAllColumnsShowFocus(true);
    view_->setEditTriggers(QAbstractItemView::NoEditTriggers);
    view_->setSelectionBehavior(QAbstractItemView::SelectRows);
    view_->setSelectionMode(mode == Mode::Open ? QAbstractItemView::ExtendedSelection : QAbstractItemView::SingleSelection);
    view_->setColumnHidden(Type, true);
    if (mode == Mode::Directory)
        view_->setColumnHidden(Size, true);
    auto *header = view_->header();
    header->setStretchLastSection(false);
    header->setDefaultAlignment(Qt::AlignLeft | Qt::AlignVCenter);
    header->setSectionResizeMode(Name, QHeaderView::Stretch);
    header->resizeSection(Size, 11 * column(this));
    header->resizeSection(Modified, 17 * column(this));
    view_->setSortingEnabled(true);
    view_->sortByColumn(Name, Qt::AscendingOrder);
    body()->addWidget(view_, row + 2, 0, 1, 2);
    body()->setRowStretch(row + 2, 1);

    key(Qt::Key_Return,
        mode == Mode::Open ? QStringLiteral("Открыть") : mode == Mode::Save ? QStringLiteral("Сохранить") : QStringLiteral("Войти"),
        "key-enter", [this] { enter(); });
    if (mode == Mode::Save)
        key(Qt::Key_F6, QStringLiteral("Создать каталог"), "key-f6", [this] { makeDirectory(); });
    else if (mode == Mode::Directory)
        key(Qt::Key_F6, QStringLiteral("Выбрать"), "key-f6", [this] { choose(); });
    key(Qt::Key_Backspace, QStringLiteral("Вверх (в списке)"), "key-backspace", [this] { up(); },view_);
    key(Qt::Key_F7, QStringLiteral("Предыдущая страница"), "key-f7",
        [this] { view_->verticalScrollBar()->triggerAction(QAbstractSlider::SliderPageStepSub); });
    key(Qt::Key_F8, QStringLiteral("Следующая страница"), "key-f8",
        [this] { view_->verticalScrollBar()->triggerAction(QAbstractSlider::SliderPageStepAdd); });
    key(Qt::Key_F3, QStringLiteral("Выход"), "key-f3", [this] { reject(); });
    key(Qt::Key_F12, QStringLiteral("Отмена"), "key-f12", [this] { reject(); });
    new QShortcut(QKeySequence(Qt::ALT | Qt::Key_Left), this, this, [this] { step(back_, forward_); });
    new QShortcut(QKeySequence(Qt::ALT | Qt::Key_Right), this, this, [this] { step(forward_, back_); });

    connect(view_, &QAbstractItemView::doubleClicked, this, [this](const QModelIndex &index) {
        if (isDir(index))
            navigate(path(index));
        else if (mode_ != Mode::Directory)
            enter();
    });
    if (mode == Mode::Save)
        connect(view_, &QAbstractItemView::clicked, this, [this](const QModelIndex &index) {
            if (!isDir(index))
                name_->setText(files_->fileName(list_->mapToSource(index)));
        });
    counter_.setSingleShot(true);
    counter_.setInterval(0);
    connect(&counter_, &QTimer::timeout, this, [this] { count(); });
    const auto later = [this] { counter_.start(); };
    connect(list_, &QAbstractItemModel::rowsInserted, this, later);
    connect(list_, &QAbstractItemModel::rowsRemoved, this, later);
    connect(list_, &QAbstractItemModel::layoutChanged, this, later);
    connect(list_, &QAbstractItemModel::modelReset, this, later);
    connect(view_->verticalScrollBar(), &QScrollBar::valueChanged, this, later);
    connect(view_->verticalScrollBar(), &QScrollBar::rangeChanged, this, later);

    QString directory = start;
    if (mode == Mode::Save && !start.isEmpty()) {
        const QFileInfo info(start);
        name_->setText(info.fileName());
        directory = info.isAbsolute() ? info.path() : QString();
    }
    // Каталог сеанса мог быть удалён после прошлого выбора; тогда панель открывается в домашнем
    // каталоге. Иначе корень оставался бы пустым при несуществующем пути в поле «Каталог»,
    // и Enter вместо выбора файла каждый раз повторял бы переход в этот каталог.
    // Каталог прошлого запуска берётся из запомненных значений панелей профиля.
    const auto lastDirectory = rememberedValue(QStringLiteral("file-panel"), QStringLiteral("directory")).toString();
    if (lastDirectory.isEmpty() || !go(lastDirectory))
        go(QDir::homePath());
    // Ошибка начального каталога остаётся в строке 2 поверх каталога сеанса.
    if (!directory.isEmpty())
        go(directory);
    if (mode == Mode::Save)
        name_->setFocus();
    else
        view_->setFocus();
    connect(this,&QDialog::finished,this,[this] {
        rememberValue(QStringLiteral("file-panel"),QStringLiteral("directory"),root_);
    });
}

QStringList FilePanel::selected() const { return selected_; }

void FilePanel::resizeEvent(QResizeEvent *event) {
    IspfPanel::resizeEvent(event);
    counter_.start();
}

void FilePanel::enter() {
    // Как в ISPF, Enter сначала обрабатывает изменённое поле «Каталог». Скрытый список означает,
    // что последний введённый каталог отклонён как сетевой при прежнем корне: возврат к этому
    // корню тоже обрабатывается как переход, иначе список остался бы скрытым.
    if (directory_->text() != QDir::toNativeSeparators(root_) || view_->isHidden()) {
        navigate(directory_->text());
        return;
    }
    const QModelIndex current = view_->currentIndex();
    if (focusWidget() == view_ && current.isValid() && isDir(current)) {
        navigate(path(current));
        return;
    }
    if (mode_ == Mode::Open) {
        openFiles();
    } else if (mode_ == Mode::Save) {
        saveFile();
    } else {
        const auto rows = view_->selectionModel()->selectedRows();
        if (!rows.isEmpty())
            navigate(path(rows.front()));
    }
}

void FilePanel::openFiles() {
    QStringList names;
    const QString typed = name_->text();
    // Несколько имён вводятся в кавычках: "a.txt" "b.txt".
    if (typed.contains(QLatin1Char('"'))) {
        for (const auto &match : QRegularExpression(QStringLiteral("\"([^\"]+)\"")).globalMatch(typed))
            names << match.captured(1);
    } else if (!typed.trimmed().isEmpty()) {
        names << typed.trimmed();
    }
    QStringList paths;
    if (names.isEmpty()) {
        // Строки списка принадлежат локальному каталогу модели и проверки пути не требуют.
        const auto rows = view_->selectionModel()->selectedRows();
        if (rows.size() == 1 && isDir(rows.front())) {
            navigate(path(rows.front()));
            return;
        }
        for (const auto &row : rows)
            if (!isDir(row))
                paths << path(row);
        if (paths.isEmpty())
            message(QStringLiteral("Выберите файл или введите имя"), "error");
        else
            finish(std::move(paths));
        return;
    }
    for (const auto &name : names) {
        const QString target = resolve(name);
        // Проверка до QFileInfo: обращение к UNC-пути выполнило бы сетевой ввод-вывод в GUI-потоке.
        if (!target.isEmpty() && !local(target)) {
            refuse(name);
            return;
        }
        if (names.size() == 1 && (target.isEmpty() || QFileInfo(target).isDir())) {
            if (navigate(name))
                name_->clear();
            return;
        }
        if (!QFileInfo(target).isFile()) {
            message(QStringLiteral("Файл не найден: ") + name, "error");
            return;
        }
        paths << target;
    }
    finish(std::move(paths));
}

void FilePanel::saveFile() {
    const QString name = name_->text();
    if (name.trimmed().isEmpty()) {
        message(QStringLiteral("Укажите имя файла"), "error");
        return;
    }
    const QString target = resolve(name);
    if (!target.isEmpty() && !local(target)) {
        refuse(name);
        return;
    }
    if (target.isEmpty() || QFileInfo(target).isDir()) {
        if (navigate(name))
            name_->clear();
        return;
    }
    finish({target});
}

void FilePanel::makeDirectory() {
    const QString name = name_->text();
    if (name.trimmed().isEmpty()) {
        message(QStringLiteral("Укажите имя файла"), "error");
        return;
    }
    const QString target = resolve(name);
    if (!target.isEmpty() && !local(target)) {
        refuse(name);
        return;
    }
    // QFileSystemModel открыт только для чтения, каталог создаётся напрямую.
    if (target.isEmpty() || !QDir().mkdir(target)) {
        message(QStringLiteral("Не удалось создать каталог: ") + name, "error");
        return;
    }
    name_->clear();
    navigate(target);
}

void FilePanel::choose() {
    const auto rows = view_->selectionModel()->selectedRows();
    const QString text = rows.isEmpty() ? directory_->text() : QDir::toNativeSeparators(path(rows.front()));
    const QString target = resolve(text);
    if (!target.isEmpty() && !local(target)) {
        refuse(text);
        return;
    }
    if (target.isEmpty() || !QFileInfo(target).isDir()) {
        message(QStringLiteral("Каталог не найден: ") + text, "error");
        return;
    }
    finish({target});
}

bool FilePanel::navigate(const QString &text) {
    const QString previous = root_;
    if (!go(text))
        return false;
    if (root_ != previous) {
        back_ << previous;
        forward_.clear();
    }
    return true;
}

void FilePanel::step(QStringList &from, QStringList &to) {
    if (from.isEmpty())
        return;
    const QString previous = root_;
    if (go(from.last())) {
        from.removeLast();
        to << previous;
    }
}

void FilePanel::up() {
    if (root_.isEmpty())
        return;
    // QDir::cleanPath не поднимается выше корня диска, поэтому корень проверяется явно.
    navigate(QDir(root_).isRoot() ? QString() : QFileInfo(root_).path());
}

bool FilePanel::go(const QString &text) {
    const QString target = text.isEmpty() ? QString() : resolve(text);
    if (!target.isEmpty()) {
        // Сетевой путь не передаётся QFileSystemModel: список пустеет, счётчик — «Строки 0 из 0».
        if (!local(target)) {
            refuse(text);
            directory_->setText(text);
            view_->selectionModel()->clear();
            view_->hide();
            count();
            return false;
        }
        if (!QFileInfo(target).isDir()) {
            message(QStringLiteral("Каталог не найден: ") + text, "error");
            directory_->setText(text);
            return false;
        }
#ifdef Q_OS_WIN
        // Без проверки прав NTFS QFileInfo::isReadable на Windows всегда возвращает true.
        const QNtfsPermissionCheckGuard permissions;
#endif
        if (!QFileInfo(target).isReadable()) {
            message(QStringLiteral("Нет доступа к каталогу: ") + text, "error");
            directory_->setText(text);
            return false;
        }
    }
    root_ = target;
    // Каталог читает фоновый QFileInfoGatherer; строки добавляются по мере чтения.
    view_->setRootIndex(list_->mapFromSource(files_->setRootPath(target)));
    view_->selectionModel()->clear();
    view_->scrollToTop();
    view_->show();
    directory_->setText(QDir::toNativeSeparators(target));
    message(QString(), nullptr);
    counter_.start();
    return true;
}

QString FilePanel::resolve(const QString &text) const {
    // UNC, \\?\ и URI не склеиваются с текущим каталогом, чтобы их отклонила проверка
    // FileDialog::local: QDir::isAbsolutePath не считает «\\?\C:\…» абсолютным путём.
    if (text.startsWith(QStringLiteral("\\\\")) || text.startsWith(QStringLiteral("//")) || text.contains(QStringLiteral("://")))
        return text;
    QString target = text;
    if (text == QStringLiteral("~") || text.startsWith(QStringLiteral("~/")) || text.startsWith(QStringLiteral("~\\")))
        target = QDir::homePath() + text.mid(1);
    else if (!QDir::isAbsolutePath(text))
        target = QDir(root_).filePath(text);
    target = QDir::cleanPath(target);
    // QDir::cleanPath оставляет «D:/..» как есть; выше корня диска — список дисков.
    return target.endsWith(QStringLiteral("/..")) ? QString() : target;
}

QString FilePanel::path(const QModelIndex &index) const {
    return QDir::cleanPath(files_->filePath(list_->mapToSource(index)));
}

bool FilePanel::isDir(const QModelIndex &index) const { return files_->isDir(list_->mapToSource(index)); }

void FilePanel::refuse(const QString &text) {
    message(QStringLiteral("Сетевые пути не поддерживаются: ") + text, "error");
}

void FilePanel::selectLuaScript() {
    script_ = true;
    view_->setSelectionMode(QAbstractItemView::SingleSelection);
    if (auto *mask = findChild<QLineEdit *>(QStringLiteral("file-mask"))) mask->setText(QStringLiteral("*.lua"));
    if (auto *key = findChild<QPushButton *>(QStringLiteral("key-enter"))) key->setText(QStringLiteral("Enter=Выполнить"));
    if (auto *hint = findChild<QLabel *>(QStringLiteral("file-key-hint")))
        hint->setText(QStringLiteral("Enter сначала переходит в изменённый каталог; на каталоге списка — входит в него. Иначе выполняет один выбранный .lua над текущей вкладкой. Backspace в списке — вверх, в полях — удалить символ. F3/F12/Esc — отмена."));
}

void FilePanel::finish(QStringList paths) {
    if (script_ && (paths.size() != 1 || !paths.front().endsWith(QStringLiteral(".lua"), Qt::CaseInsensitive))) {
        message(QStringLiteral("Выберите ровно один файл .lua"), "error");
        return;
    }
    selected_ = std::move(paths);
    // Каталог сохраняется в профиле, чтобы следующий запуск открыл панель в нём же.
    rememberValue(QStringLiteral("file-panel"), QStringLiteral("directory"), root_);
    accept();
}

void FilePanel::count() {
    const int total = view_->isHidden() ? 0 : list_->rowCount(view_->rootIndex());
    if (!total) {
        setCounter(QStringLiteral("Строки 0 из 0"));
        return;
    }
    const QModelIndex first = view_->indexAt(QPoint(0, 0));
    const QModelIndex last = view_->indexAt(QPoint(0, view_->viewport()->height() - 1));
    setCounter(QStringLiteral("Строки %1-%2 из %3")
                   .arg(first.isValid() ? first.row() + 1 : 1)
                   .arg(last.isValid() ? last.row() + 1 : total)
                   .arg(total));
}
} // namespace uniedit
