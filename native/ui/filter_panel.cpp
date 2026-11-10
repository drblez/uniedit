#include "search_dialog.h"
#include <QCheckBox>
#include <QPushButton>
#include <QSpinBox>

namespace uniedit {
// filterMode не создаёт отдельный способ передачи длинного запроса: остаётся
// тот же admission/chunk протокол. Проверка типа операции повторяется в Go.
void SearchDialog::filterMode(bool exclude) {
    setTitle(exclude ? QStringLiteral("Исключить видимые совпадения") : QStringLiteral("Оставить строки с текстом"));
    // Фильтр работает только по текущему документу: строки дисковой области скрыты (макет 6).
    fixScope();
    regexp_->setChecked(false); regexp_->hide();
    word_->setChecked(false); word_->hide();
    hideRow(seconds_);
    // Надпись клавиши в строке клавиш содержит её имя: «Enter=Действие».
    all_->setText(exclude ? QStringLiteral("Enter=Исключить") : QStringLiteral("Enter=Оставить"));
}
} // namespace uniedit
