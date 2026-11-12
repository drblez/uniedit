#include "search_dialog.h"
#include <QCheckBox>
#include <QPushButton>
#include <QSpinBox>

namespace uniedit {
// filterMode не создаёт отдельный способ передачи длинного запроса: остаётся
// тот же admission/chunk протокол. Проверка типа операции повторяется в Go.
void SearchDialog::filterMode(bool exclude) {
    setPatternCaption(QStringLiteral("Текст для поиска:"));
    setProperty("uniedit-memory-key",exclude?"exclude-search":"only-search");
    setTitle(exclude ? QStringLiteral("Исключить видимые совпадения") : QStringLiteral("Оставить строки с текстом"));
    // Фильтр работает только по текущему документу: строки дисковой области скрыты (макет 6).
    fixScope();
    regexp_->setChecked(false); regexp_->hide();
    word_->setChecked(false); word_->hide();
    regexp_->setProperty("uniedit-transient",true);
    word_->setProperty("uniedit-transient",true);
    hideRow(seconds_);
    all_->setText(exclude ? executeShortcutName()+QStringLiteral("=Исключить") : executeShortcutName()+QStringLiteral("=Оставить"));
}
} // namespace uniedit
