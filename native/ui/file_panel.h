#ifndef UNIEDIT_FILE_PANEL_H
#define UNIEDIT_FILE_PANEL_H
#include "ispf_panel.h"
#include <QStringList>
#include <QTimer>
class QFileSystemModel;
class QSortFilterProxyModel;
class QModelIndex;
class QTreeView;
namespace uniedit {
/** Файловая панель ISPF (макеты 1–3) вместо QFileDialog. Список каталога читает
 * фоновый QFileInfoGatherer модели QFileSystemModel, GUI не блокируется. Сетевые
 * пути, URI и пространство \\?\ отклоняются в строке 2 и не передаются модели. */
class FilePanel final : public IspfPanel {
  public:
    /** Open — один или несколько существующих файлов; Save — один путь без
     * подтверждения перезаписи; Directory — один существующий каталог. */
    enum class Mode { Open, Save, Directory };
    /** @param parent Окно-владелец; @param mode Режим панели.
     * @param title Заголовок панели и windowTitle.
     * @param start Open и Directory — начальный каталог; Save — имя или полный путь
     * сохраняемого файла. Пустое значение — последний каталог сеанса или домашний. */
    FilePanel(QWidget *parent, Mode mode, const QString &title, const QString &start);
    /** @return Абсолютные локальные пути с разделителем «/» после accept; до него пусто. */
    QStringList selected() const;
    /** Выбирает ровно один .lua для явного выполнения; меняет подписи, маску
     * и проверку accept. Параметров/результата нет, файлов/скриптов не выполняет. */
    void selectLuaScript();

  protected:
    /** Пересчитывает счётчик строк: при изменении высоты списка меняется видимая часть. */
    void resizeEvent(QResizeEvent *event) override;

  private:
    /** Enter: изменённое поле «Каталог» — переход, иначе действие режима. */
    void enter();
    /** Open: имена из поля «Имя файла» либо выделенные файлы. */
    void openFiles();
    /** Save: путь из поля «Имя файла». */
    void saveFile();
    /** F6 в Save: создаёт каталог с именем из поля «Имя файла» и переходит в него. */
    void makeDirectory();
    /** F6 в Directory: выделенный каталог, без выделения — каталог из поля. */
    void choose();
    /** Переход с записью в историю Alt+←; @return успешен ли переход. */
    bool navigate(const QString &text);
    /** Переход по истории: из from в каталог, текущий — в to. */
    void step(QStringList &from, QStringList &to);
    /** Каталог выше текущего; от корня диска — список дисков. */
    void up();
    /** Проверяет каталог и показывает его без записи в историю; "" — список дисков. */
    bool go(const QString &text);
    /** Абсолютный путь введённого имени относительно текущего каталога; «~» — домашний. */
    QString resolve(const QString &text) const;
    /** Абсолютный путь строки списка с разделителем «/». */
    QString path(const QModelIndex &index) const;
    bool isDir(const QModelIndex &index) const;
    /** Сообщение строки 2 об отклонённом сетевом пути. */
    void refuse(const QString &text);
    /** Принимает результат, запоминает каталог сеанса и закрывает панель. */
    void finish(QStringList paths);
    /** Обновляет счётчик «Строки a-b из n» по видимой части списка. */
    void count();

    /** script_ включает дополнительную проверку одного Lua-файла. */
    bool script_ = false;
    Mode mode_;
    QFileSystemModel *files_;
    /** Локальная FileListModel из file_panel.cpp: столбцы и формат строк макета. */
    QSortFilterProxyModel *list_;
    QTreeView *view_;
    QLineEdit *directory_, *name_ = nullptr;
    /** root_ — показанный каталог с разделителем «/»; пусто — список дисков. */
    QString root_;
    QStringList back_, forward_, selected_;
    /** Объединяет обновления счётчика за один проход цикла событий: модель
     * добавляет строки порциями, а пересчёт видимых строк раскладывает весь список. */
    QTimer counter_;
};
} // namespace uniedit
#endif
