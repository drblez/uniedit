#include "search_dialog.h"
#include <QCheckBox>
#include <QComboBox>
#include <QPushButton>
#include <QSpinBox>

namespace uniedit {
// filterMode не создаёт отдельный способ передачи длинного запроса: остаётся
// тот же admission/chunk протокол. Проверка типа операции повторяется в Go.
void SearchDialog::filterMode(bool exclude) {
    setWindowTitle(exclude ? QStringLiteral("Исключить видимые совпадения") : QStringLiteral("Оставить строки с текстом"));
    scope_->setCurrentIndex(scope_->findData(1));
    scope_->setEnabled(false);
    regexp_->setChecked(false); regexp_->hide();
    word_->setChecked(false); word_->hide();
    seconds_->hide(); next_->hide();
    all_->setText(exclude ? QStringLiteral("Исключить") : QStringLiteral("Оставить"));
}
} // namespace uniedit
