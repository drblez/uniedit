#ifndef UNIEDIT_PROFILE_SETTINGS_H
#define UNIEDIT_PROFILE_SETTINGS_H
#include <QDialog>
#include <QJsonObject>
#include <functional>
namespace uniedit {
/** Создаёт неблокирующий редактор preferences.
 * @param parent QObject владелец; @param input schema 1 без текста документов.
 * @param finish Возвращает owned JSON при Accepted, пустой при Cancel.
 * @return Новое QObject окно, не меняющее preferences до ответа Go. */
QDialog *profileDialog(QWidget *parent, const QJsonObject &input,
                       std::function<void(QByteArray)> finish);
} // namespace uniedit
#endif
