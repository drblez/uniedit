#include "bridge.h"
#include "file_panel.h"
#include "main_window.h"
#include <QAction>
#include <QApplication>
#include <QDragEnterEvent>
#include <QDropEvent>
#include <QFileDialog>
#include <QLineEdit>
#include <QMimeData>
#include <QPushButton>
#include <QTreeView>
#include <QScopeGuard>
#include <QTemporaryDir>
#include <QTemporaryFile>
#include <QTextEdit>
#include <QTimer>
#include <QUrl>
#include <QtTest/QTest>
#include <vector>

class FileDialogTest final : public QObject {
    Q_OBJECT
  private slots:
    void localDropWaitsForCreditAndKeepsAllFiles() {
        std::vector<ue_event> events;
        bool busy = true;
        uniedit::MainWindow window([&](ue_event event) {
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
        window.globalActions(uint64_t(1) << UE_ACTION_OPEN);
        QMimeData mime;
        QList<QUrl> urls;
        for (int i = 0; i < 9; i++)
            urls.append(QUrl::fromLocalFile(QStringLiteral("/tmp/файл %1.txt").arg(i)));
        mime.setUrls(urls);
        QDragEnterEvent enter(QPointF(10, 10), Qt::CopyAction, &mime, Qt::LeftButton,
                              Qt::NoModifier);
        QApplication::sendEvent(&window, &enter);
        QVERIFY(enter.isAccepted());
        QDropEvent drop(QPointF(10, 10), Qt::CopyAction, &mime, Qt::LeftButton, Qt::NoModifier);
        QApplication::sendEvent(&window, &drop);
        QVERIFY(drop.isAccepted());
        QTest::qWait(30);
        QCOMPARE(events.size(), size_t(0));
        busy = false;
        for (size_t i = 0; i < 9; i++) {
            QTRY_COMPARE(events.size(), i + 1);
            QTest::qWait(15);
            QCOMPARE(events.size(), i + 1);
            QCOMPARE(events[i].kind, uint32_t(UE_EVENT_OPEN_PATH));
            QCOMPARE(events[i].status, uint32_t(UE_OK));
            QVERIFY(events[i].payload_handle);
            uint8_t bytes[256]{};
            uint64_t written = 0;
            QCOMPARE(ue_payload_read(events[i].payload_handle, 0, bytes, sizeof(bytes), &written),
                     UE_OK);
            QCOMPARE(QString::fromUtf8(reinterpret_cast<const char *>(bytes), qsizetype(written)),
                     urls[qsizetype(i)].toLocalFile());
            QCOMPARE(window.openPathDone(events[i].arg1 + 1), UE_STALE_REVISION);
            QCOMPARE(window.openPathDone(events[i].arg1), UE_OK);
        }
    }
    void remoteDropIsRejectedBeforeAnyEvent() {
        int sent = 0;
        uniedit::MainWindow window([&](ue_event) {
            sent++;
            return UE_OK;
        });
        window.globalActions(uint64_t(1) << UE_ACTION_OPEN);
        QMimeData mime;
        mime.setUrls({QUrl(QStringLiteral("https://example.invalid/data"))});
        QDragEnterEvent enter(QPointF(10, 10), Qt::CopyAction, &mime, Qt::LeftButton,
                              Qt::NoModifier);
        QApplication::sendEvent(&window, &enter);
        QVERIFY(!enter.isAccepted());
        QTest::qWait(20);
        QCOMPARE(sent, 0);
    }
    void cancelStopsPendingNamesAndStaleACK() {
        std::vector<ue_event> events;
        uniedit::MainWindow window([&](ue_event event) {
            events.push_back(event);
            return UE_OK;
        });
        auto cleanup = qScopeGuard([&] {
            for (const auto &event : events)
                if (event.payload_handle)
                    ue_payload_free(event.payload_handle);
        });
        window.globalActions(uint64_t(1) << UE_ACTION_OPEN);
        QMimeData mime;
        mime.setUrls({QUrl::fromLocalFile(QStringLiteral("/tmp/a")),
                      QUrl::fromLocalFile(QStringLiteral("/tmp/b"))});
        QDragEnterEvent enter(QPointF(10, 10), Qt::CopyAction, &mime, Qt::LeftButton,
                              Qt::NoModifier);
        QApplication::sendEvent(&window, &enter);
        QVERIFY(enter.isAccepted());
        QDropEvent drop(QPointF(10, 10), Qt::CopyAction, &mime, Qt::LeftButton, Qt::NoModifier);
        QApplication::sendEvent(&window, &drop);
        QVERIFY(drop.isAccepted());
        QTRY_COMPARE(events.size(), size_t(1));
        QCOMPARE(window.cancelOpen(), UE_OK);
        QCOMPARE(window.openPathDone(events[0].arg1), UE_STALE_REVISION);
        QTest::qWait(30);
        QCOMPARE(events.size(), size_t(1));
    }
    void dropInsideTextViewIsAnOpenRequest() {
        std::vector<ue_event> events;
        uniedit::MainWindow window([&](ue_event event) {
            events.push_back(event);
            return UE_OK;
        });
        auto cleanup = qScopeGuard([&] {
            for (const auto &event : events)
                if (event.payload_handle)
                    ue_payload_free(event.payload_handle);
        });
        window.globalActions(uint64_t(1) << UE_ACTION_OPEN);
        auto *editor = new QTextEdit;
        editor->setPlainText(QStringLiteral("прежний текст"));
        QCOMPARE(window.addView(1, 1, 1, 1, editor), UE_OK);
        QMimeData mime;
        mime.setUrls({QUrl::fromLocalFile(QStringLiteral("/tmp/new-file"))});
        QDragEnterEvent enter(QPointF(10, 10), Qt::CopyAction, &mime, Qt::LeftButton,
                              Qt::NoModifier);
        QApplication::sendEvent(editor->viewport(), &enter);
        QVERIFY(enter.isAccepted());
        QDropEvent drop(QPointF(10, 10), Qt::CopyAction, &mime, Qt::LeftButton, Qt::NoModifier);
        QApplication::sendEvent(editor->viewport(), &drop);
        QVERIFY(drop.isAccepted());
        QTRY_COMPARE(events.size(), size_t(1));
        QCOMPARE(editor->toPlainText(), QStringLiteral("прежний текст"));
        QCOMPARE(window.cancelOpen(), UE_OK);
    }
    void commandCreatesLocalExistingFilesDialog() {
        ue_handle app = 0;
        QCOMPARE(ue_app_create(1, &app), UE_OK);
        QCOMPARE(ue_app_show(app), UE_OK);
        auto cleanup = qScopeGuard([&] { ue_app_dispose(app); });
        ue_request request{};
        request.size = sizeof(request);
        request.major = 1;
        request.request_id = 1;
        request.kind = UE_CMD_OPEN_DIALOG;
        QCOMPARE(ue_submit(app, &request), UE_OK);
        // Открытие файла выполняет панель ISPF FilePanel в режиме Open (макет 1), а не QFileDialog.
        uniedit::FilePanel *dialog = nullptr;
        QTRY_VERIFY(([&] {
            for (auto *widget : QApplication::topLevelWidgets())
                if ((dialog = dynamic_cast<uniedit::FilePanel *>(
                         widget->findChild<QDialog *>(QStringLiteral("open-local-files")))))
                    return true;
            return false;
        })());
        QVERIFY(!dialog->findChild<QFileDialog *>());
        QCOMPARE(dialog->windowTitle(), QStringLiteral("Открыть файл"));
        QCOMPARE(dialog->windowModality(), Qt::WindowModal);
        auto *names = dialog->findChild<QLineEdit *>(QStringLiteral("file-name"));
        QVERIFY(names);
        QCOMPARE(dialog->findChild<QTreeView *>(QStringLiteral("file-list"))->selectionMode(),
                 QAbstractItemView::ExtendedSelection);
        QStringList keys;
        for (auto *button : dialog->findChildren<QPushButton *>())
            if (button->property("ispf").toString() == QStringLiteral("key"))
                keys << button->text();
        QCOMPARE(keys, (QStringList{QStringLiteral("Enter=Открыть"), QStringLiteral("Backspace=Вверх (в списке)"),
                                    QStringLiteral("F7=Предыдущая страница"), QStringLiteral("F8=Следующая страница"),
                                    QStringLiteral("F3=Выход"), QStringLiteral("F12=Отмена")}));
        dialog->reject();
    }
};
QTEST_MAIN(FileDialogTest)
#include "file_dialog_test.moc"
