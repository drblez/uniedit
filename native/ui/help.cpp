#include "help.h"
#include "file_panel.h"
#include "ScintillaEditBase.h"
#include "big_file_view.h"
#include "bridge.h"
#include "command_bar.h"
#include "ispf_panel.h"
#include "line_command_gutter.h"
#include "results_panel.h"
#include "search_dialog.h"
#include "structure_model.h"
#include <QApplication>
#include <QEvent>
#include <QGridLayout>
#include <QKeyEvent>
#include <QLineEdit>
#include <QPlainTextEdit>
#include <QStringList>

namespace uniedit {
namespace {
/** HelpKeyFilter вызывает справку по F1 в окнах, где сочетание меню главного окна
 * не действует (диалоги и панели ISPF); в главном окне F1 обрабатывает действие меню. */
class HelpKeyFilter final : public QObject {
  public:
    HelpKeyFilter(QWidget *owner, std::function<void()> show) : QObject(owner), owner_(owner), show_(std::move(show)) {}

  protected:
    bool eventFilter(QObject *watched, QEvent *event) override {
        if (event->type() == QEvent::KeyPress) {
            auto *key = static_cast<QKeyEvent *>(event);
            const auto *active = QApplication::activeWindow();
            // Повторный F1 в открытой справке новую панель не открывает.
            if (key->key() == Qt::Key_F1 && key->modifiers() == Qt::NoModifier && active != owner_ &&
                !(active && active->objectName() == QStringLiteral("uniedit-help"))) {
                show_();
                return true;
            }
        }
        return QObject::eventFilter(watched, event);
    }

  private:
    QWidget *owner_;
    std::function<void()> show_;
};

/** title возвращает заголовок панели справки темы. */
QString title(HelpTopic topic) {
    switch (topic) {
    case HelpTopic::Editor: return QStringLiteral("Справка - редактор");
    case HelpTopic::Browse: return QStringLiteral("Справка - просмотр");
    case HelpTopic::Command: return QStringLiteral("Справка - Command ===>");
    case HelpTopic::LineCommands: return QStringLiteral("Справка - строковые команды");
    case HelpTopic::Results: return QStringLiteral("Справка - результаты поиска");
    case HelpTopic::Structure: return QStringLiteral("Справка - структура");
    case HelpTopic::Search: return QStringLiteral("Справка - поиск и фильтр");
    case HelpTopic::Panel: return QStringLiteral("Справка - панель");
    case HelpTopic::Scripts: return QStringLiteral("Справка - Lua и Base64");
    case HelpTopic::Files: return QStringLiteral("Справка - выбор файлов и каталогов");
    case HelpTopic::Profile: return QStringLiteral("Справка - профиль и клавиши");
    case HelpTopic::Input: return QStringLiteral("Справка - ввод значения");
    case HelpTopic::General: break;
    }
    return QStringLiteral("Справка - UniEdit");
}
} // namespace

HelpTopic helpTopic(const QWidget *focus) {
    for (auto *widget = focus; widget; widget = widget->parentWidget()) {
        if (dynamic_cast<const CommandBar *>(widget))
            return HelpTopic::Command;
        if (dynamic_cast<const LineCommandGutter *>(widget))
            return HelpTopic::LineCommands;
        if (dynamic_cast<const ResultsPanel *>(widget))
            return HelpTopic::Results;
        if (dynamic_cast<const StructureDock *>(widget))
            return HelpTopic::Structure;
        if (dynamic_cast<const SearchDialog *>(widget))
            return HelpTopic::Search;
        if (widget->objectName()==QStringLiteral("uniedit-lua-dialog"))return HelpTopic::Scripts;
        if (dynamic_cast<const FilePanel *>(widget))return HelpTopic::Files;
        if (widget->objectName()==QStringLiteral("uniedit-profile-dialog"))return HelpTopic::Profile;
        if (widget->objectName()==QStringLiteral("uniedit-input-dialog") && widget->findChild<QLineEdit *>(QStringLiteral("input-value")))return HelpTopic::Input;
        if (dynamic_cast<const IspfPanel *>(widget))
            return HelpTopic::Panel;
        if (dynamic_cast<const BigFileView *>(widget))
            return HelpTopic::Browse;
        if (dynamic_cast<const ScintillaEditBase *>(widget))
            return HelpTopic::Editor;
    }
    return HelpTopic::General;
}

QString helpText(HelpTopic topic, const std::function<QString(uint64_t)> &shortcut, const QString &mode) {
    // key подставляет действующее сочетание пункта меню: профиль может его переназначить.
    const auto key = [&shortcut](uint64_t id) {
        const auto value = shortcut(id);
        return value.isEmpty() ? QStringLiteral("через меню") : value;
    };
    QStringList lines;
    switch (topic) {
    case HelpTopic::Editor:
        lines << QStringLiteral("Режим: %1.").arg(mode.isEmpty() ? QStringLiteral("редактор") : mode)
              << QString()
              << QStringLiteral("Правка: Отменить - %1, Повторить - %2, Вырезать - %3,")
                     .arg(key(UE_ACTION_UNDO), key(UE_ACTION_REDO), key(UE_ACTION_CUT))
              << QStringLiteral("Копировать - %1, Вставить - %2, Выделить всё - %3.")
                     .arg(key(UE_ACTION_COPY), key(UE_ACTION_PASTE), key(UE_ACTION_SELECT_ALL))
              << QStringLiteral("Сохранить - %1, Сохранить как - %2.").arg(key(UE_ACTION_SAVE), key(UE_ACTION_SAVE_AS))
              << QStringLiteral("Поиск: Найти - %1, Найти далее - %2, Заменить - %3, Перейти к строке - %4.")
                     .arg(key(UE_ACTION_FIND), key(UE_ACTION_FIND_NEXT), key(UE_ACTION_REPLACE), key(UE_ACTION_GOTO_LINE))
              << QStringLiteral("Выделенный блок до 1 МиБ подставляется в поле запроса поиска.")
              << QStringLiteral("Командная строка Command ===> - %1; строковые команды - меню Вид.").arg(key(UE_ACTION_COMMAND))
              << QStringLiteral("Фильтр (меню Фильтр): только строки с текстом, контекст, исключение, сброс.")
              << QString()
              << QStringLiteral("Полный буфер - весь документ в окне редактора. Рабочее окно - большой")
              << QStringLiteral("документ правится по частям; выделить всё, копирование, поиск, замена,")
              << QStringLiteral("отмена и сохранение относятся ко всему документу.")
              << QStringLiteral("Недопустимые байты показываются инвертированными блоками xHH и")
              << QStringLiteral("сохраняются без изменений. Символ, которого нет в кодировке документа,")
              << QStringLiteral("предлагает перевести документ в UTF-8.")
              << QStringLiteral("Правка диапазона со скрытыми фильтром строками выполняется над всем")
              << QStringLiteral("диапазоном, после неё фильтр снимается.");
        lines << QStringLiteral("Правка → Строки и отступы: Ctrl+D — дублировать, Alt+Up/Down —")
              << QStringLiteral("переместить строки, Ctrl+]/Ctrl+[ — изменить отступ.")
              << QStringLiteral("Ctrl+Shift+U/Ctrl+U — прописные/строчные буквы выделения, включая кириллицу.")
              << QStringLiteral("Эти команды доступны в полном представлении редактируемого документа.")
              << QStringLiteral("Вид → Настройки редактора: шрифт, автоматический размер, отступы и скобки.")
              << QStringLiteral("F11 включает и отключает полноэкранный режим.");
        break;
    case HelpTopic::Browse:
        lines << QStringLiteral("Просмотр: файл читается с диска без копии, текст не изменяется.")
              << QString()
              << QStringLiteral("Навигация: стрелки, PageUp/PageDown, Home/End; полоса справа -")
              << QStringLiteral("позиция во всём файле.")
              << QStringLiteral("Копировать - %1, Выделить всё - %2, Найти - %3, Найти далее - %4,")
                     .arg(key(UE_ACTION_COPY), key(UE_ACTION_SELECT_ALL), key(UE_ACTION_FIND), key(UE_ACTION_FIND_NEXT))
              << QStringLiteral("Перейти к строке - %1.").arg(key(UE_ACTION_GOTO_LINE))
              << QStringLiteral("Меню Просмотр: Наблюдать файл - показывать дописанные строки;")
              << QStringLiteral("Прокручивать к концу; Подготовить редактирование - создать копию и")
              << QStringLiteral("открыть редактор; Построить индекс.")
              << QStringLiteral("Фильтр и строковые команды X/XX доступны и в просмотре.");
        break;
    case HelpTopic::Command:
        lines << QStringLiteral("Enter - выполнить, стрелки вверх/вниз - история, Tab - дополнить имя.")
              << QStringLiteral("Имена нечувствительны к регистру; строки - в двойных кавычках,")
              << QStringLiteral("внутри допустимы \\\" и \\\\.")
              << QString()
              << QStringLiteral("FIND \"x\"              следующее совпадение от курсора")
              << QStringLiteral("CHANGE \"x\" \"y\"       заменить следующее совпадение")
              << QStringLiteral("CHANGE \"x\" \"y\" ALL   заменить все, включая скрытые строки")
              << QStringLiteral("LOCATE n              перейти к исходной строке n")
              << QStringLiteral("ONLY \"x\"              оставить строки с текстом")
              << QStringLiteral("EXCLUDE \"x\"           скрыть видимые строки с текстом")
              << QStringLiteral("CONTEXT n             показать n соседних строк")
              << QStringLiteral("RESET EXCLUDED        сбросить фильтр")
              << QStringLiteral("COLS, COLS ON, COLS OFF  шкала колонок")
              << QStringLiteral("Короткие формы: F = FIND, C = CHANGE, X = EXCLUDE, L = LOCATE.")
              << QString()
              << QStringLiteral("Показать или скрыть командную строку - %1.").arg(key(UE_ACTION_COMMAND));
        break;
    case HelpTopic::LineCommands:
        lines << QStringLiteral("Метка набирается прямо в поле номера строки и заменяет номер;")
              << QStringLiteral("Enter выполняет весь набор. Пустое поле снова показывает номер.")
              << QString()
              << QStringLiteral("I, In        вставить n пустых строк после строки")
              << QStringLiteral("D, Dn        удалить n строк")
              << QStringLiteral("DD ... DD    удалить диапазон")
              << QStringLiteral("R, Rn        повторить строку n раз")
              << QStringLiteral("RR ... RR    повторить блок строк")
              << QStringLiteral("C, Cn        скопировать n строк; цель — A или B")
              << QStringLiteral("M, Mn        перенести n строк; цель — A или B")
              << QStringLiteral("CC ... CC    скопировать диапазон; цель - A (после) или B (перед)")
              << QStringLiteral("MM ... MM    перенести диапазон; цель - A или B")
              << QStringLiteral("X, Xn        скрыть n строк")
              << QStringLiteral("XX ... XX    скрыть диапазон")
              << QString()
              << QStringLiteral("Метки проверяются до изменения: при ошибке не меняется ничего.")
              << QStringLiteral("Изменение текста - одна запись истории.");
        break;
    case HelpTopic::Results:
        lines << QStringLiteral("Строки найденных совпадений; Enter или двойной щелчок - перейти.")
              << QStringLiteral("Предыдущие/Следующие - страницы выдачи; номер результата - переход")
              << QStringLiteral("к строке выдачи; Совпадение - номер совпадения в строке.")
              << QStringLiteral("Копировать, Экспорт всего набора, Экспорт выбранного, Экспорт или")
              << QStringLiteral("копирование диапазона; Повторить в новый набор.")
              << QStringLiteral("Фильтр готовой выдачи и Соседи выбранной строки не перечитывают файлы.");
        break;
    case HelpTopic::Structure:
        lines << QStringLiteral("Дерево JSON, JSON Lines или XML текущего документа.")
              << QStringLiteral("Выбор узла выделяет его в тексте; двойной щелчок - раскрыть.")
              << QStringLiteral("Раскрыть, В текст, Копировать путь / значение, Родитель, К корню,")
              << QStringLiteral("Предыдущие/Следующие - страницы по 128 узлов, Курсор - дерево.")
              << QStringLiteral("После правки текста дерево перестраивается при следующем действии.");
        break;
    case HelpTopic::Search:
        lines << QStringLiteral("Поле образца: Enter - новая строка, %1 - выполнить.").arg(executeShortcutName())
              << QStringLiteral("%1 в любом поле - найти всё (для фильтра - применить),").arg(executeShortcutName())
              << QStringLiteral("F5 - найти далее, F4 - список, F6 - каталог: когда кнопки доступны.")
              << QStringLiteral("F3 или F12 - выход.")
              << QStringLiteral("Область: текущий документ, открытые документы или каталог.")
              << QStringLiteral("Регулярные выражения - синтаксис RE2 (Go), построчно; замена: $1,")
              << QStringLiteral("${имя}, $$. Срок вызова регулярного выражения задаётся в панели")
              << QStringLiteral("(по умолчанию 30 с); остальные операции по сроку не прерываются.");
        break;
    case HelpTopic::Panel:
        lines << QStringLiteral("Номер пункта и Enter - выбрать; Enter без номера, F3, F12 или Esc -")
              << QStringLiteral("отмена. Подписи внизу панели можно нажимать мышью.");
        break;
    case HelpTopic::Scripts:
        lines << QStringLiteral("Выберите один локальный .lua. Enter сначала обрабатывает каталог;")
              << QStringLiteral("иначе выполняет скрипт над текущей вкладкой. F3/F12/Esc отменяют выбор.")
              << QStringLiteral("editor.read() читает выделение, без него — весь документ, порциями;")
              << QStringLiteral("editor.write(bytes) готовит замену. Успех — одна группа Undo, ошибка")
              << QStringLiteral("или Cancel отменяет draft. Файл на диске автоматически не сохраняется.")
              << QStringLiteral("Base64/URL-safe находятся в меню «Скрипты → Base64»; они также")
              << QStringLiteral("обрабатывают выделение либо весь документ. Пробелы в Base64 допустимы.")
              << QStringLiteral("Скрипты не запускаются при открытии файла или восстановлении сеанса.");
        break;
    case HelpTopic::Files:
        lines << QStringLiteral("Enter после изменения поля «Каталог» - перейти в указанный каталог.")
              << QStringLiteral("Enter на каталоге в списке - войти. Иначе - открыть или сохранить файл.")
              << QStringLiteral("В режиме выбора каталога F6 выбирает его; в сохранении F6 создаёт")
              << QStringLiteral("каталог из поля «Имя файла». Backspace в списке - вверх, в полях -")
              << QStringLiteral("удалить символ. F7/F8 - предыдущая/следующая страница списка.")
              << QStringLiteral("F3, F12 и Esc отменяют выбор.");
        break;
    case HelpTopic::Profile:
        lines << QStringLiteral("Шрифт и размер текста задаются для всех вкладок.")
              << QStringLiteral("Автоматический подбор вмещает заданное число строк и столбцов")
              << QStringLiteral("в область текста; при изменении окна размер пересчитывается.")
              << QStringLiteral("Параметры правки: видимые пробелы и окончания строк, направляющие,")
              << QStringLiteral("ширина табуляции, пробелы вместо неё, отметка столбца и прокрутка ниже конца.")
              << QStringLiteral("В поле сочетания клавиши записываются; Tab завершает ввод.")
              << QStringLiteral("В остальных полях Enter - применить; F4 - открыть список;")
              << QStringLiteral("F3, F12 и Esc - отменить. Кнопки внизу доступны мышью из любого поля.");
        break;
    case HelpTopic::Input:
        lines << QStringLiteral("Введите значение. Enter выполняет действие; значение проверяется")
              << QStringLiteral("после подтверждения. F3, F12 и Esc отменяют ввод.");
        break;
    case HelpTopic::General:
        lines << QStringLiteral("Открыть - %1, Открыть для просмотра - %2, Новый - %3.")
                     .arg(key(UE_ACTION_OPEN), key(UE_ACTION_OPEN_BROWSE), key(UE_ACTION_NEW))
              << QStringLiteral("Файлы можно перетащить в окно.")
              << QStringLiteral("Меню: Файл, Правка, Поиск, Фильтр, Вид (Command ===>, строковые")
              << QStringLiteral("команды, профиль и клавиши), Структура (JSON, JSON Lines, XML),")
              << QStringLiteral("Скрипты (Lua, Base64), Просмотр (наблюдение), Справка (по месту, журнал")
              << QStringLiteral("редактора на просмотр).");
        break;
    }
    lines << QString()
          << QStringLiteral("Долгая операция: если файловый шаг идёт дольше 2 с, строка состояния")
          << QStringLiteral("сообщает об этом; %1 останавливает операцию.").arg(key(UE_ACTION_CANCEL))
          << QStringLiteral("Справка по текущему месту - F1; закрыть - F3, F12 или Esc.");
    return lines.join(QChar('\n'));
}

void showHelp(QWidget *parent, HelpTopic topic, const QString &text) {
    auto *panel = new IspfPanel(parent, title(topic));
    panel->setObjectName(QStringLiteral("uniedit-help"));
    panel->setAttribute(Qt::WA_DeleteOnClose);
    auto *body = new QPlainTextEdit(text, panel);
    body->setObjectName(QStringLiteral("help-text"));
    body->setReadOnly(true);
    body->setLineWrapMode(QPlainTextEdit::NoWrap);
    body->setMinimumHeight(body->fontMetrics().lineSpacing() * 22);
    panel->body()->addWidget(body, 0, 0);
    panel->key(Qt::Key_F3, QStringLiteral("Выход"), "key-f3", [panel] { panel->reject(); });
    panel->key(Qt::Key_F12, QStringLiteral("Отмена"), "key-f12", [panel] { panel->reject(); });
    panel->open();
    body->setFocus();
}

void installHelpKey(QWidget *owner, std::function<void()> show) {
    qApp->installEventFilter(new HelpKeyFilter(owner, std::move(show)));
}
} // namespace uniedit
