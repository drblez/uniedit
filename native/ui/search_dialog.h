#ifndef UNIEDIT_SEARCH_DIALOG_H
#define UNIEDIT_SEARCH_DIALOG_H
#include "bridge.h"
#include <QDialog>
#include <QJsonObject>
#include <functional>
class QPlainTextEdit;
class QLineEdit;
class QCheckBox;
class QComboBox;
class QSpinBox;
class QLabel;
class QPushButton;
namespace uniedit {
/** Диалог поиска без файлового обхода и без полной UTF-8 копии большого запроса.
 * После Submit input фиксируется; Go сначала допускает память, затем читает
 * pattern по bounded UTF-16→UTF-8 порциям. QString/QWidget не пересекают C ABI. */
class SearchDialog final : public QDialog {
  public:
    /** @param current Доступен текущий документ; @param opened Есть открытые документы.
     * @param directory Выбрать дисковую область сразу; @param parent Окно-владелец.
     * @param replace Замена всего текущего root, без дисковой/оконной области. */
    /** Настраивает общий admitted transfer для буквального ONLY/EXCLUDE.
     * @param exclude true выбирает ручное исключение frozen видимых строк.
     * Текст запроса по-прежнему передаётся порциями после допуска памяти. */
    void filterMode(bool exclude);
    /** Выбирает структурную роль поиска.
     * @param keys true — ключи, false — значения JSON.
     * Результат — настройка admitted literal-only диалога без изменения текста. */
    void jsonMode(bool keys);
    /** Выбирает decoded literal XML поиск.
     * @param attributes true — атрибуты, false — текст; только настройка UI. */
    void xmlMode(bool attributes);
    /** Настраивает expression и namespace JSON без ограничения input длины. */
    void xpathMode();
    SearchDialog(bool current, bool opened, bool directory, QWidget *parent,bool replace = false);
    /** @param handler Получает верхнюю оценку UTF-8 bytes без materialize запроса.
     * Возвращает UE_OK после принятия bounded budget event либо ошибку очереди.
     * Callback заимствован до destruction этого QObject. */
    void prepareHandler(std::function<ue_status(uint64_t)> handler);
    /** @param credit Допущенный дополнительный RAM peak для query transfer.
     * @param metadata Получает scope/options без pattern только при успехе.
     * @return UE_OK либо resource/invalid; полный текст здесь не копируется. */
    ue_status grant(uint64_t credit, QJsonObject &metadata);
    /** @param offset UTF-16 cursor, возвращённый предыдущей порцией, с нуля.
     * @param bytes Получает UTF-8 порцию ≤64 КиБ с полными codepoints.
     * @param next Следующий UTF-16 cursor; @param done Достигнут конец query.
     * @param replacement Читать поле замены вместо pattern.
     * @return UE_OK либо invalid/resource; вход не меняется, весь query не копируется. */
    ue_status read(uint64_t offset, QByteArray &bytes, uint64_t &next, bool &done,bool replacement = false) const;
    /** @param message Пользовательская причина отказа без pattern/пути в журнале.
     * Возвращает редактирование после отклонённого допуска, не закрывая окно. */
    void retry(const QString &message);
    /** @return Верхняя оценка UTF-8 размера, без полной QString/UTF-8 копии. */
    uint64_t patternUpperBytes() const;
  private:
    /** QObject-дети принадлежат диалогу; полный запрос живёт только в query document. */
    QPlainTextEdit *pattern_;
    /** Шаблон живёт в отдельном native document и также передаётся порциями. */
    QPlainTextEdit *replacement_ = nullptr;
    bool replace_ = false;
    QLineEdit *directory_;
    QCheckBox *regexp_, *sensitive_, *word_, *recursive_;
    QComboBox *scope_, *encoding_;
    QSpinBox *seconds_;
    QLabel *message_;
    QPushButton *all_, *next_, *browse_;
    /** Один immutable pending submit, без неограниченной очереди на Accept. */
    bool submitted_ = false, granted_ = false, nextAction_ = false;
    uint64_t characters_ = 0;
    uint64_t replacementCharacters_ = 0;
    std::function<ue_status(uint64_t)> prepare_;
    /** Фиксирует query/options и инициирует бюджет до первой полной копии. */
    void submit(bool next);
    /** Меняет только доступность полей дискового поиска. */
    void scopeChanged();
    /** Замораживает/возвращает input после submit/отказа. */
    void inputEnabled(bool enabled);
};
} // namespace uniedit
#endif
