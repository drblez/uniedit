#include "result_options.h"
#include <QHBoxLayout>
#include <QPlainTextEdit>
#include <QPushButton>
#include <QVBoxLayout>
namespace uniedit {
ResultOptions::ResultOptions(QWidget *parent, std::function<void(bool)> action)
    : QWidget(parent) {
  auto *layout = new QVBoxLayout(this);
  auto *buttons = new QHBoxLayout;
  for (const auto context : {false, true}) {
    auto *button =
        new QPushButton(context ? QStringLiteral("Соседи выбранной строки")
                                : QStringLiteral("Фильтр готовой выдачи…"),
                        this);
    button->setObjectName(context ? "results-neighbours" : "results-filter");
    buttons->addWidget(button);
    QObject::connect(button, &QPushButton::clicked, this,
                     [=] { action(context); });
  }
  auto *hide = new QPushButton(QStringLiteral("Скрыть соседей"), this);
  buttons->addWidget(hide);
  buttons->addStretch();
  layout->addLayout(buttons);
  preview_ = new QPlainTextEdit(this);
  preview_->setObjectName("results-context");
  preview_->setReadOnly(true);
  preview_->setMaximumHeight(130);
  preview_->hide();
  layout->addWidget(preview_);
  QObject::connect(hide, &QPushButton::clicked, preview_, &QWidget::hide);
}
void ResultOptions::context(const QString &text) {
  if (text.size() <= 65536) {
    preview_->setPlainText(text);
    preview_->show();
  }
}
} // namespace uniedit
