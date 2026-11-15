#include "bridge.h"
#include "dialogs.h"
#include "file_dialog.h"
#include "file_panel.h"
#include "search_dialog.h"
#include <QAbstractItemModel>
#include <QApplication>
#include <QCheckBox>
#include <QDir>
#include <QFile>
#include <QFileInfo>
#include <QLabel>
#include <QLineEdit>
#include <QPointer>
#include <QPushButton>
#include <QRegularExpression>
#include <QScopeGuard>
#include <QSettings>
#include <QTemporaryDir>
#include <QTreeView>
#include <QtTest/QTest>
#include <vector>
#ifdef Q_OS_WIN
#include <windows.h>
#endif

namespace {
using Mode = uniedit::FilePanel::Mode;

void write(const QString &path, qsizetype size) {
    QFile file(path);
    QVERIFY(file.open(QIODevice::WriteOnly));
    QCOMPARE(file.write(QByteArray(size, 'x')), qint64(size));
}
QTreeView *list(QWidget &panel) { return panel.findChild<QTreeView *>(QStringLiteral("file-list")); }
QLineEdit *edit(QWidget &panel, const char *name) { return panel.findChild<QLineEdit *>(QString::fromLatin1(name)); }
QString label(QWidget &panel, const char *name) { return panel.findChild<QLabel *>(QString::fromLatin1(name))->text(); }
int rows(QWidget &panel) { return list(panel)->model()->rowCount(list(panel)->rootIndex()); }
/** Имена строк списка в порядке показа. */
QStringList names(QWidget &panel) {
    QStringList result;
    auto *view = list(panel);
    for (int row = 0; row < rows(panel); ++row)
        result << view->model()->index(row, 0, view->rootIndex()).data().toString();
    return result;
}
QModelIndex row(QWidget &panel, const QString &name) {
    auto *view = list(panel);
    for (int row = 0; row < rows(panel); ++row) {
        const auto index = view->model()->index(row, 0, view->rootIndex());
        if (index.data().toString() == name)
            return index;
    }
    return {};
}
/** Подписи строки функциональных клавиш в порядке создания. */
QStringList keys(QWidget &panel) {
    QStringList result;
    for (auto *button : panel.findChildren<QPushButton *>())
        if (button->property("ispf").toString() == QStringLiteral("key"))
            result << button->text();
    return result;
}
void enter(QWidget *widget) {
    widget->setFocus();
    QTest::keyClick(widget, Qt::Key_Return);
}
QString native(const QString &path) { return QDir::toNativeSeparators(path); }
QString payload(const ue_event &event) {
    QByteArray bytes(4096, 0);
    uint64_t written = 0;
    if (ue_payload_read(event.payload_handle, 0, reinterpret_cast<uint8_t *>(bytes.data()), uint64_t(bytes.size()), &written) != UE_OK)
        return {};
    return QString::fromUtf8(bytes.constData(), qsizetype(written));
}
} // namespace

/** Контракты файловой панели ISPF (макеты 1, 1а, 2, 3) и её вызовов из FileDialog, Dialogs и SearchDialog. */
class FilePanelTests final : public QObject {
    Q_OBJECT
  private slots:
    /** Имена сортируются с учётом чисел, размеры — по числовому значению. */
    void naturalNamesAndNumericSizes() {
        QTemporaryDir dir;
        QVERIFY(dir.isValid());
        QVERIFY(QDir(dir.path()).mkdir(QStringLiteral("sub")));
        write(dir.filePath(QStringLiteral("file2.txt")), 4812);
        write(dir.filePath(QStringLiteral("file10.txt")), 7);
        uniedit::FilePanel panel(nullptr, Mode::Open, QStringLiteral("Открыть файл"), dir.path());
        panel.show();
        QTRY_COMPARE(names(panel), (QStringList{QStringLiteral(".."), QStringLiteral("sub"),
                                               QStringLiteral("file2.txt"), QStringLiteral("file10.txt")}));
        list(panel)->sortByColumn(1, Qt::AscendingOrder);
        QTRY_COMPARE(names(panel), (QStringList{QStringLiteral(".."), QStringLiteral("sub"),
                                               QStringLiteral("file10.txt"), QStringLiteral("file2.txt")}));
    }
    /** Столбцы и формат строк, маска, скрытые файлы, переходы, история, «~» и список дисков. */
    void navigationMaskAndHidden() {
        QTemporaryDir dir;
        QVERIFY(dir.isValid());
        QVERIFY(QDir(dir.path()).mkdir(QStringLiteral("sub")));
        write(dir.filePath(QStringLiteral("a.txt")), 4812);
        write(dir.filePath(QStringLiteral("b.md")), 7);
        write(dir.filePath(QStringLiteral(".hidden.txt")), 1);
#ifdef Q_OS_WIN
        QVERIFY(SetFileAttributesW(reinterpret_cast<LPCWSTR>(native(dir.filePath(QStringLiteral(".hidden.txt"))).utf16()),
                                   FILE_ATTRIBUTE_HIDDEN));
#endif
        uniedit::FilePanel panel(nullptr, Mode::Open, QStringLiteral("Открыть файл"), dir.path());
        panel.show();
        QVERIFY(QTest::qWaitForWindowActive(&panel));
        auto *view = list(panel);
        auto *directory = edit(panel, "file-directory");
        QCOMPARE(directory->text(), native(dir.path()));
        QTRY_COMPARE(names(panel), (QStringList{QStringLiteral(".."), QStringLiteral("sub"), QStringLiteral("a.txt"), QStringLiteral("b.md")}));
        QTRY_COMPARE(label(panel, "ispf-counter"), QStringLiteral("Строки 1-4 из 4"));
        auto *model = view->model();
        QCOMPARE(model->headerData(0, Qt::Horizontal).toString(), QStringLiteral("Имя"));
        QCOMPARE(model->headerData(1, Qt::Horizontal).toString(), QStringLiteral("Размер"));
        QCOMPARE(model->headerData(3, Qt::Horizontal).toString(), QStringLiteral("Изменён"));
        QVERIFY(view->isColumnHidden(2));
        QVERIFY(!view->isColumnHidden(1));
        const auto file = row(panel, QStringLiteral("a.txt"));
        QCOMPARE(file.siblingAtColumn(1).data().toString(), QStringLiteral("4 812"));
        QVERIFY(QRegularExpression(QStringLiteral("^\\d{4}-\\d\\d-\\d\\d \\d\\d:\\d\\d$")).match(file.siblingAtColumn(3).data().toString()).hasMatch());
        QVERIFY(file.data(Qt::DecorationRole).isNull());
        QCOMPARE(row(panel, QStringLiteral("sub")).siblingAtColumn(1).data().toString(), QStringLiteral("<КАТАЛОГ>"));
        QCOMPARE(row(panel, QStringLiteral("..")).siblingAtColumn(1).data().toString(), QStringLiteral("<КАТАЛОГ>"));
        QVERIFY(row(panel, QStringLiteral("..")).siblingAtColumn(3).data().toString().isEmpty());

        auto *mask = edit(panel, "file-mask");
        QCOMPARE(mask->text(), QStringLiteral("*"));
        mask->setText(QStringLiteral("*.md"));
        QTRY_COMPARE(names(panel), (QStringList{QStringLiteral(".."), QStringLiteral("sub"), QStringLiteral("b.md")}));
        mask->setText(QStringLiteral("*.txt; *.md"));
        QTRY_COMPARE(rows(panel), 4);
        auto *hidden = panel.findChild<QCheckBox *>(QStringLiteral("file-hidden"));
        QCOMPARE(hidden->text(), QStringLiteral("Показывать скрытые файлы"));
        hidden->setChecked(true);
        QTRY_VERIFY(names(panel).contains(QStringLiteral(".hidden.txt")));

        enter(edit(panel, "file-name"));
        QCOMPARE(label(panel, "ispf-message"), QStringLiteral("Выберите файл или введите имя"));
        edit(panel, "file-name")->setText(QStringLiteral("нет.txt"));
        enter(edit(panel, "file-name"));
        QCOMPARE(label(panel, "ispf-message"), QStringLiteral("Файл не найден: нет.txt"));
        edit(panel, "file-name")->clear();
        directory->setText(QStringLiteral("нет"));
        enter(directory);
        QCOMPARE(label(panel, "ispf-message"), QStringLiteral("Каталог не найден: нет"));

        directory->setText(QStringLiteral("sub"));
        enter(directory);
        QCOMPARE(directory->text(), native(dir.filePath(QStringLiteral("sub"))));
        QVERIFY(label(panel, "ispf-message").isEmpty());
        QTRY_COMPARE(names(panel), QStringList{QStringLiteral("..")});
        view->setFocus();
        QTest::keyClick(view, Qt::Key_Backspace);
        QCOMPARE(directory->text(), native(dir.path()));
        QTest::keyClick(view, Qt::Key_Left, Qt::AltModifier);
        QCOMPARE(directory->text(), native(dir.filePath(QStringLiteral("sub"))));
        QTest::keyClick(view, Qt::Key_Right, Qt::AltModifier);
        QCOMPARE(directory->text(), native(dir.path()));
        QTRY_VERIFY(row(panel, QStringLiteral("sub")).isValid());
        view->setCurrentIndex(row(panel, QStringLiteral("sub")));
        enter(view);
        QCOMPARE(directory->text(), native(dir.filePath(QStringLiteral("sub"))));
        QTRY_VERIFY(row(panel, QStringLiteral("..")).isValid());
        view->setCurrentIndex(row(panel, QStringLiteral("..")));
        enter(view);
        QCOMPARE(directory->text(), native(dir.path()));

        directory->setText(QStringLiteral("~"));
        enter(directory);
        QCOMPARE(directory->text(), native(QDir::cleanPath(QDir::homePath())));
        directory->setText(QDir::rootPath());
        enter(directory);
        QCOMPARE(directory->text(), native(QDir::rootPath()));
        view->setFocus();
        QTest::keyClick(view, Qt::Key_Backspace);
        QVERIFY(directory->text().isEmpty());
        QTRY_VERIFY(rows(panel) > 0);
        QTest::keyClick(view, Qt::Key_Left, Qt::AltModifier);
        QCOMPARE(directory->text(), native(QDir::rootPath()));

        directory->setText(native(dir.path()));
        enter(directory);
        QTRY_VERIFY(row(panel, QStringLiteral("b.md")).isValid());
        view->selectionModel()->select(row(panel, QStringLiteral("a.txt")), QItemSelectionModel::Select | QItemSelectionModel::Rows);
        view->selectionModel()->select(row(panel, QStringLiteral("b.md")), QItemSelectionModel::Select | QItemSelectionModel::Rows);
        enter(edit(panel, "file-name"));
        QCOMPARE(panel.result(), int(QDialog::Accepted));
        auto selected = panel.selected();
        selected.sort();
        QCOMPARE(selected, (QStringList{dir.filePath(QStringLiteral("a.txt")), dir.filePath(QStringLiteral("b.md"))}));
    }
    /** Save возвращает один путь; щелчок по файлу переносит имя; Dialogs вид 1 передаёт путь Go. */
    void saveReturnsOnePath() {
        QTemporaryDir dir;
        QVERIFY(dir.isValid());
        write(dir.filePath(QStringLiteral("a.txt")), 1);
        uniedit::FilePanel panel(nullptr, Mode::Save, QStringLiteral("Сохранить как"), dir.filePath(QStringLiteral("новый.txt")));
        panel.show();
        QVERIFY(QTest::qWaitForWindowActive(&panel));
        auto *name = edit(panel, "file-name");
        QCOMPARE(name->text(), QStringLiteral("новый.txt"));
        QCOMPARE(edit(panel, "file-directory")->text(), native(dir.path()));
        QCOMPARE(keys(panel), (QStringList{QStringLiteral("Enter=Сохранить"), QStringLiteral("F6=Создать каталог"),
                                           QStringLiteral("Backspace=Вверх (в списке)"), QStringLiteral("F7=Предыдущая страница"),
                                           QStringLiteral("F8=Следующая страница"), QStringLiteral("F3=Выход"), QStringLiteral("F12=Отмена")}));
        auto *view = list(panel);
        QTRY_VERIFY(row(panel, QStringLiteral("a.txt")).isValid());
        QTest::mouseClick(view->viewport(), Qt::LeftButton, {}, view->visualRect(row(panel, QStringLiteral("a.txt"))).center());
        QCOMPARE(name->text(), QStringLiteral("a.txt"));
        name->clear();
        enter(name);
        QCOMPARE(label(panel, "ispf-message"), QStringLiteral("Укажите имя файла"));
        name->setText(QStringLiteral("новый.txt"));
        enter(name);
        QCOMPARE(panel.result(), int(QDialog::Accepted));
        QCOMPARE(panel.selected(), QStringList{dir.filePath(QStringLiteral("новый.txt"))});

        QWidget owner;
        std::vector<ue_event> events;
        uniedit::Dialogs dialogs(&owner, [&](ue_event event) { events.push_back(event); return UE_OK; });
        auto cleanup = qScopeGuard([&] {
            for (const auto &event : events)
                if (event.payload_handle)
                    ue_payload_free(event.payload_handle);
        });
        ue_request request{};
        request.size = sizeof(request);
        request.major = 1;
        request.request_id = 5;
        request.arg0 = 1;
        QCOMPARE(dialogs.open(request, dir.filePath(QStringLiteral("x.txt")).toUtf8()), UE_OK);
        auto *save = dynamic_cast<uniedit::FilePanel *>(owner.findChild<QDialog *>(QStringLiteral("uniedit-save-dialog")));
        QVERIFY(save);
        QCOMPARE(save->windowTitle(), QStringLiteral("Сохранить как"));
        QCOMPARE(edit(*save, "file-name")->text(), QStringLiteral("x.txt"));
        enter(edit(*save, "file-name"));
        QTRY_COMPARE(events.size(), size_t(1));
        QCOMPARE(events[0].kind, uint32_t(UE_EVENT_DIALOG));
        QCOMPARE(events[0].arg0, uint64_t(1));
        QCOMPARE(events[0].arg1, uint64_t(1));
        QCOMPARE(payload(events[0]), dir.filePath(QStringLiteral("x.txt")));
        request.request_id = 6;
        QCOMPARE(dialogs.open(request, QByteArray("y.txt")), UE_OK);
        // Первая панель удаляется через deleteLater и до этого имеет тот же objectName.
        QDialog *second = nullptr;
        QTRY_VERIFY(([&] {
            for (auto *candidate : owner.findChildren<QDialog *>(QStringLiteral("uniedit-save-dialog")))
                if (candidate->isVisible())
                    second = candidate;
            return second != nullptr;
        })());
        QCOMPARE(edit(*second, "file-name")->text(), QStringLiteral("y.txt"));
        QVERIFY(QTest::qWaitForWindowActive(second));
        QTest::keyClick(edit(*second, "file-name"), Qt::Key_F12);
        QTRY_COMPARE(events.size(), size_t(2));
        QCOMPARE(events[1].arg1, uint64_t(0));
        QVERIFY(!events[1].payload_handle);
    }
    /** Удалённый каталог сеанса заменяется домашним: Enter сохраняет файл, а не переходит в удалённый каталог. */
    void removedSessionDirectory() {
        QTemporaryDir target;
        QVERIFY(target.isValid());
        {
            QTemporaryDir removed;
            QVERIFY(removed.isValid());
            uniedit::FilePanel panel(nullptr, Mode::Save, QStringLiteral("Сохранить как"), removed.filePath(QStringLiteral("a.txt")));
            enter(edit(panel, "file-name"));
            QCOMPARE(panel.result(), int(QDialog::Accepted));
        }
        uniedit::FilePanel panel(nullptr, Mode::Save, QStringLiteral("Сохранить как"), QString());
        QCOMPARE(edit(panel, "file-directory")->text(), native(QDir::cleanPath(QDir::homePath())));
        QVERIFY(label(panel, "ispf-message").isEmpty());
        edit(panel, "file-name")->setText(target.filePath(QStringLiteral("b.txt")));
        enter(edit(panel, "file-name"));
        QCOMPARE(panel.result(), int(QDialog::Accepted));
        QCOMPARE(panel.selected(), QStringList{target.filePath(QStringLiteral("b.txt"))});
    }
    /** F6 в Save создаёт каталог из поля «Имя файла» и переходит в него. */
    void f6CreatesDirectory() {
        QTemporaryDir dir;
        QVERIFY(dir.isValid());
        uniedit::FilePanel panel(nullptr, Mode::Save, QStringLiteral("Сохранить как"), dir.filePath(QStringLiteral("f.txt")));
        panel.show();
        QVERIFY(QTest::qWaitForWindowActive(&panel));
        auto *name = edit(panel, "file-name");
        name->setText(QStringLiteral("каталог"));
        name->setFocus();
        QTest::keyClick(name, Qt::Key_F6);
        QVERIFY(QFileInfo(dir.filePath(QStringLiteral("каталог"))).isDir());
        QCOMPARE(edit(panel, "file-directory")->text(), native(dir.filePath(QStringLiteral("каталог"))));
        QVERIFY(name->text().isEmpty());
        QVERIFY(panel.isVisible());
        QTest::keyClick(name, Qt::Key_F6);
        QCOMPARE(label(panel, "ispf-message"), QStringLiteral("Укажите имя файла"));
        QCOMPARE(panel.findChild<QLabel *>(QStringLiteral("ispf-message"))->property("ispf").toString(), QStringLiteral("error"));
        list(panel)->setFocus();
        QTest::keyClick(list(panel), Qt::Key_Backspace);
        QCOMPARE(edit(panel, "file-directory")->text(), native(dir.path()));
        name->setText(QStringLiteral("каталог"));
        name->setFocus();
        QTest::keyClick(name, Qt::Key_F6);
        QCOMPARE(label(panel, "ispf-message"), QStringLiteral("Не удалось создать каталог: каталог"));
    }
    /** Directory: в списке только каталоги; F6 выбирает выделенный каталог, без выделения — из поля. */
    void directoryChoosesWithF6() {
        QTemporaryDir dir;
        QVERIFY(dir.isValid());
        QVERIFY(QDir(dir.path()).mkdir(QStringLiteral("sub")));
        write(dir.filePath(QStringLiteral("a.txt")), 1);
        {
            uniedit::FilePanel panel(nullptr, Mode::Directory, QStringLiteral("Область поиска"), dir.path());
            panel.show();
            QVERIFY(QTest::qWaitForWindowActive(&panel));
            QTRY_COMPARE(names(panel), (QStringList{QStringLiteral(".."), QStringLiteral("sub")}));
            QVERIFY(list(panel)->isColumnHidden(1));
            QVERIFY(!edit(panel, "file-name"));
            QVERIFY(!edit(panel, "file-mask"));
            QCOMPARE(panel.findChild<QCheckBox *>(QStringLiteral("file-hidden"))->text(), QStringLiteral("Показывать скрытые каталоги"));
            QCOMPARE(keys(panel), (QStringList{QStringLiteral("Enter=Войти"), QStringLiteral("F6=Выбрать"),
                                               QStringLiteral("Backspace=Вверх (в списке)"), QStringLiteral("F7=Предыдущая страница"),
                                               QStringLiteral("F8=Следующая страница"), QStringLiteral("F3=Выход"), QStringLiteral("F12=Отмена")}));
            auto *view = list(panel);
            view->setCurrentIndex(row(panel, QStringLiteral("sub")));
            enter(view);
            QCOMPARE(edit(panel, "file-directory")->text(), native(dir.filePath(QStringLiteral("sub"))));
            QTest::keyClick(view, Qt::Key_Backspace);
            QTRY_VERIFY(row(panel, QStringLiteral("sub")).isValid());
            view->setCurrentIndex(row(panel, QStringLiteral("sub")));
            QTest::keyClick(view, Qt::Key_F6);
            QCOMPARE(panel.result(), int(QDialog::Accepted));
            QCOMPARE(panel.selected(), QStringList{dir.filePath(QStringLiteral("sub"))});
        }
        {
            uniedit::FilePanel panel(nullptr, Mode::Directory, QStringLiteral("Область поиска"), dir.path());
            panel.show();
            QVERIFY(QTest::qWaitForWindowActive(&panel));
            auto *directory = edit(panel, "file-directory");
            directory->setFocus();
            QTest::keyClick(directory, Qt::Key_F6);
            QCOMPARE(panel.selected(), QStringList{dir.path()});
        }
        uniedit::SearchDialog search(true, false, true, nullptr, false);
        search.show();
        QVERIFY(QTest::qWaitForWindowActive(&search));
        auto *target = search.findChild<QLineEdit *>(QStringLiteral("search-directory"));
        target->setText(dir.path());
        auto *browse = search.findChild<QPushButton *>(QStringLiteral("search-browse"));
        QVERIFY(browse);
        QCOMPARE(browse->text(), QStringLiteral("F6=Выбор"));
        browse->click();
        auto *picker = dynamic_cast<uniedit::FilePanel *>(search.findChild<QDialog *>());
        QVERIFY(picker);
        QCOMPARE(picker->windowTitle(), QStringLiteral("Область поиска"));
        QVERIFY(QTest::qWaitForWindowActive(picker));
        QTRY_VERIFY(row(*picker, QStringLiteral("sub")).isValid());
        list(*picker)->setCurrentIndex(row(*picker, QStringLiteral("sub")));
        QTest::keyClick(list(*picker), Qt::Key_F6);
        QCOMPARE(target->text(), dir.filePath(QStringLiteral("sub")));
    }
    /** UNC, \\?\ и URI отклоняются в строке 2; модель их не получает, событие OpenPath не создаётся. */
    void uncRejectedWithoutEvent() {
        QWidget owner;
        int sent = 0;
        uniedit::FileDialog files(&owner, [&](ue_event event) {
            ++sent;
            if (event.payload_handle)
                ue_payload_free(event.payload_handle);
            return UE_OK;
        });
        QCOMPARE(files.open(), UE_OK);
        QPointer<QDialog> panel = owner.findChild<QDialog *>(QStringLiteral("open-local-files"));
        QVERIFY(panel);
        auto *directory = edit(*panel, "file-directory");
        directory->setText(QStringLiteral("\\\\fs01\\обмен"));
        enter(directory);
        QCOMPARE(label(*panel, "ispf-message"), QStringLiteral("Сетевые пути не поддерживаются: \\\\fs01\\обмен"));
        QCOMPARE(label(*panel, "ispf-counter"), QStringLiteral("Строки 0 из 0"));
        QCOMPARE(directory->text(), QStringLiteral("\\\\fs01\\обмен"));
        QVERIFY(list(*panel)->isHidden());
        directory->setText(native(QDir::homePath()));
        enter(directory);
        QVERIFY(!list(*panel)->isHidden());
        auto *name = edit(*panel, "file-name");
        for (const auto &path : {QStringLiteral("\\\\fs01\\обмен\\a.txt"), QStringLiteral("\\\\?\\C:\\a.txt"),
                                 QStringLiteral("//fs01/обмен/a.txt"), QStringLiteral("file:///C:/a.txt")}) {
            name->setText(path);
            enter(name);
            QCOMPARE(label(*panel, "ispf-message"), QStringLiteral("Сетевые пути не поддерживаются: ") + path);
            QVERIFY(panel->isVisible());
        }
        QTest::qWait(30);
        QCOMPARE(sent, 0);
        QVERIFY(!files.ready());
        panel->reject();
        QTRY_VERIFY(files.ready());
        QCOMPARE(sent, 0);
    }
    /** Несколько имён в кавычках передаются по одному пути с ожиданием кредита и ACK. */
    void openSeveralWithBackpressure() {
        QTemporaryDir dir;
        QVERIFY(dir.isValid());
        const QStringList files{QStringLiteral("a.txt"), QStringLiteral("b.txt"), QStringLiteral("c.txt")};
        for (const auto &file : files)
            write(dir.filePath(file), 1);
        QWidget owner;
        std::vector<ue_event> events;
        bool busy = true;
        uniedit::FileDialog dialog(&owner, [&](ue_event event) {
            if (busy)
                return UE_BUSY;
            events.push_back(event);
            return UE_OK;
        });
        auto cleanup = qScopeGuard([&] {
            for (const auto &event : events)
                if (event.payload_handle)
                    ue_payload_free(event.payload_handle);
        });
        QCOMPARE(dialog.open(), UE_OK);
        QCOMPARE(dialog.open(), UE_BUSY);
        QPointer<QDialog> panel = owner.findChild<QDialog *>(QStringLiteral("open-local-files"));
        QVERIFY(panel);
        auto *directory = edit(*panel, "file-directory");
        directory->setText(native(dir.path()));
        enter(directory);
        QCOMPARE(directory->text(), native(dir.path()));
        auto *name = edit(*panel, "file-name");
        name->setText(QStringLiteral("\"a.txt\" \"b.txt\" \"c.txt\""));
        enter(name);
        QCOMPARE(panel->result(), int(QDialog::Accepted));
        QTest::qWait(30);
        QCOMPARE(events.size(), size_t(0));
        busy = false;
        for (size_t i = 0; i < size_t(files.size()); ++i) {
            QTRY_COMPARE(events.size(), i + 1);
            QTest::qWait(15);
            QCOMPARE(events.size(), i + 1);
            QCOMPARE(events[i].kind, uint32_t(UE_EVENT_OPEN_PATH));
            QCOMPARE(events[i].status, uint32_t(UE_OK));
            QCOMPARE(payload(events[i]), dir.filePath(files[qsizetype(i)]));
            QCOMPARE(dialog.acknowledge(events[i].arg1), UE_OK);
        }
        QTRY_VERIFY(dialog.ready());
    }
    /** Пути длиннее MAX_PATH открываются и сохраняются при включённом LongPathsEnabled. */
    void longPath() {
#ifdef Q_OS_WIN
        // Реестр ограничивает Windows. Linux/macOS проверяют собственные длинные
        // пути, не обращаясь к Windows-настройке и не пропуская весь native gate.
        QSettings registry(QStringLiteral("HKEY_LOCAL_MACHINE\\SYSTEM\\CurrentControlSet\\Control\\FileSystem"), QSettings::NativeFormat);
        if (registry.value(QStringLiteral("LongPathsEnabled")).toInt() != 1)
            QSKIP("LongPathsEnabled выключен: длинные пути Windows недоступны");
#endif
        QTemporaryDir dir;
        QVERIFY(dir.isValid());
        QString deep = dir.path();
        while (deep.size() <= 300)
            deep += QLatin1Char('/') + QString(40, QChar(0x434));
        QVERIFY(QDir().mkpath(deep));
        write(deep + QStringLiteral("/файл.txt"), 3);
        {
            uniedit::FilePanel panel(nullptr, Mode::Open, QStringLiteral("Открыть файл"), deep);
            QCOMPARE(edit(panel, "file-directory")->text(), native(deep));
            QTRY_COMPARE(names(panel), (QStringList{QStringLiteral(".."), QStringLiteral("файл.txt")}));
            edit(panel, "file-name")->setText(QStringLiteral("файл.txt"));
            enter(edit(panel, "file-name"));
            QCOMPARE(panel.selected(), QStringList{deep + QStringLiteral("/файл.txt")});
        }
        uniedit::FilePanel panel(nullptr, Mode::Save, QStringLiteral("Сохранить как"), deep + QStringLiteral("/новый.txt"));
        enter(edit(panel, "file-name"));
        QCOMPARE(panel.selected(), QStringList{deep + QStringLiteral("/новый.txt")});
    }
    /** Каталог читает фоновый поток: панель создаётся до появления строк, строки приходят позже. */
    void noGuiBlockOnDirectoryRead() {
        QTemporaryDir dir;
        QVERIFY(dir.isValid());
        for (int i = 0; i < 3000; ++i)
            write(dir.filePath(QStringLiteral("f%1.txt").arg(i, 4, 10, QLatin1Char('0'))), 1);
        uniedit::FilePanel panel(nullptr, Mode::Open, QStringLiteral("Открыть файл"), dir.path());
        QCOMPARE(rows(panel), 0);
        QCOMPARE(label(panel, "ispf-counter"), QString());
        panel.show();
        QTRY_COMPARE_WITH_TIMEOUT(rows(panel), 3001, 30000);
        QTRY_VERIFY(label(panel, "ispf-counter").endsWith(QStringLiteral(" из 3001")));
    }
};
QTEST_MAIN(FilePanelTests)
#include "file_panel_test.moc"
