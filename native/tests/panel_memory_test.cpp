#include "bridge.h"
#include "panel_memory.h"
#include <QApplication>
#include <QCheckBox>
#include <QComboBox>
#include <QDialog>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLineEdit>
#include <QSpinBox>
#include <QtTest/QTest>
#include <vector>

/** Проверяет запоминание значений панелей между открытиями и передачу их в Go. */
class PanelMemoryTest final : public QObject {
    Q_OBJECT
    /** Создаёт панель с запоминаемыми и незапоминаемыми элементами. */
    static QDialog *panel() {
        auto *dialog = new QDialog;
        dialog->setObjectName(QStringLiteral("test-panel"));
        auto *box = new QCheckBox(dialog); box->setObjectName(QStringLiteral("flag"));
        auto *combo = new QComboBox(dialog); combo->setObjectName(QStringLiteral("encoding"));
        combo->addItems({QStringLiteral("UTF-8"), QStringLiteral("CP866")});
        auto *scope = new QComboBox(dialog); scope->setObjectName(QStringLiteral("scope"));
        scope->addItems({QStringLiteral("буфер"), QStringLiteral("каталог")});
        scope->setProperty("uniedit-transient", true);
        auto *spin = new QSpinBox(dialog); spin->setObjectName(QStringLiteral("seconds")); spin->setRange(1, 1000);
        auto *answer = new QLineEdit(dialog); answer->setObjectName(QStringLiteral("answer"));
        auto *folder = new QLineEdit(dialog); folder->setObjectName(QStringLiteral("folder"));
        folder->setProperty("uniedit-remember", true);
        uniedit::installPanelMemory(dialog);
        return dialog;
    }
  private slots:
    /** Значения закрытой панели подставляются в новую; временные поля не запоминаются;
     * состояние уходит в очередь событий JSON-ом. */
    void valuesSurviveReopenAndReachGo() {
        std::vector<QByteArray> sent;
        uniedit::setPanelMemorySink([&](ue_event e) {
            if (e.kind == UE_EVENT_PANEL_STATE) {
                QByteArray data(65536, 0); uint64_t written = 0;
                ue_payload_read(e.payload_handle, 0, reinterpret_cast<uint8_t *>(data.data()), uint64_t(data.size()), &written);
                ue_payload_free(e.payload_handle);
                data.resize(qsizetype(written)); sent.push_back(data);
            }
            return UE_OK;
        });
        uniedit::loadPanelMemory({});
        auto *first = panel();
        first->show();
        first->findChild<QCheckBox *>(QStringLiteral("flag"))->setChecked(true);
        first->findChild<QComboBox *>(QStringLiteral("encoding"))->setCurrentIndex(1);
        first->findChild<QComboBox *>(QStringLiteral("scope"))->setCurrentIndex(1);
        first->findChild<QSpinBox *>(QStringLiteral("seconds"))->setValue(45);
        first->findChild<QLineEdit *>(QStringLiteral("answer"))->setText(QStringLiteral("1"));
        first->findChild<QLineEdit *>(QStringLiteral("folder"))->setText(QStringLiteral("D:/logs"));
        first->reject();
        delete first;
        QCOMPARE(sent.size(), size_t(1));
        const auto stored = QJsonDocument::fromJson(sent[0]).object().value(QStringLiteral("test-panel")).toObject();
        QCOMPARE(stored.value(QStringLiteral("flag")).toBool(), true);
        QVERIFY(!stored.contains(QStringLiteral("scope")));
        QVERIFY(!stored.contains(QStringLiteral("answer")));
        auto *second = panel();
        second->show();
        QVERIFY(second->findChild<QCheckBox *>(QStringLiteral("flag"))->isChecked());
        QCOMPARE(second->findChild<QComboBox *>(QStringLiteral("encoding"))->currentText(), QStringLiteral("CP866"));
        QCOMPARE(second->findChild<QComboBox *>(QStringLiteral("scope"))->currentIndex(), 0);
        QCOMPARE(second->findChild<QSpinBox *>(QStringLiteral("seconds"))->value(), 45);
        QCOMPARE(second->findChild<QLineEdit *>(QStringLiteral("answer"))->text(), QString());
        QCOMPARE(second->findChild<QLineEdit *>(QStringLiteral("folder"))->text(), QStringLiteral("D:/logs"));
        second->reject();
        delete second;
        // Без изменений повторная передача не нужна.
        QCOMPARE(sent.size(), size_t(1));
        uniedit::setPanelMemorySink({});
    }
};

QTEST_MAIN(PanelMemoryTest)
#include "panel_memory_test.moc"
