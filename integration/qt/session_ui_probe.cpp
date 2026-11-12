// go:build integration
#include "ScintillaEditBase.h"
#include "big_file_view.h"
#include <QApplication>
#include <QDockWidget>
#include <QMainWindow>
#include <QTabBar>
#include <QTabWidget>
#include <QTimer>
#include <QToolBar>
#include <QtTest/QTest>
#include <atomic>
namespace {
std::atomic<int> sessionUI{-1};
std::atomic<int> sessionSelected{0};
/** Находит оболочку только текущего изолированного тестового QApplication. */
QMainWindow *sessionWindow() {
  for (auto *w : QApplication::topLevelWidgets())
    if (w->objectName() == QStringLiteral("uniedit-main-window"))
      return qobject_cast<QMainWindow *>(w);
  return nullptr;
}
} // namespace
/** Снимает видимость панелей и wrap активной вкладки на GUI-потоке. */
extern "C" int ue_session_ui_read() {
  sessionUI = -1;
  return QMetaObject::invokeMethod(
      QCoreApplication::instance(),
      [] {
        auto *w = sessionWindow();
        if (!w)
          return;
        int state = 0;
        if (auto *bar =
                w->findChild<QToolBar *>(QStringLiteral("command-toolbar"));
            bar && !bar->isHidden())
          state |= 1;
        if (auto *bar =
                w->findChild<QWidget *>(QStringLiteral("line-command-gutter"));
            bar && !bar->isHidden())
          state |= 2;
        if (auto *tabs =
                w->findChild<QTabWidget *>(QStringLiteral("document-tabs"))) {
          auto *editor =
              qobject_cast<ScintillaEditBase *>(tabs->currentWidget());
          if (auto *browse =
                  dynamic_cast<uniedit::BigFileView *>(tabs->currentWidget()))
            editor = browse->wrappedEditor();
          if (editor && editor->send(SCI_GETWRAPMODE) != SC_WRAP_NONE)
            state |= 8;
        }
        sessionUI = state;
      },
      Qt::QueuedConnection);
}
/** Возвращает -1 до снимка, затем bitmap commands/lines/wrap. */
extern "C" int ue_session_ui_state() { return sessionUI.load(); }
/** Выбирает вкладку по безопасному имени тестового файла; результат читается
 * отдельно. */
extern "C" int ue_session_ui_select_title(const char *text) {
  const auto title = QString::fromUtf8(text);
  sessionSelected = 0;
  return QMetaObject::invokeMethod(
      QCoreApplication::instance(),
      [title] {
        auto *w = sessionWindow();
        if (!w)
          return;
        auto *tabs =
            w->findChild<QTabWidget *>(QStringLiteral("document-tabs"));
        if (!tabs)
          return;
        for (int i = 0; i < tabs->count(); ++i)
          if (tabs->tabText(i) == title) {
            tabs->setCurrentIndex(i);
            sessionSelected = 1;
            return;
          }
        sessionSelected = -1;
      },
      Qt::QueuedConnection);
}
/** Возвращает 0 до выбора, 1 при успехе, -1 при отсутствии заголовка. */
extern "C" int ue_session_ui_selected() { return sessionSelected.load(); }
/** Отправляет F2 через реальный focus widget и стандартную Qt shortcut
 * маршрутизацию. */
extern "C" int ue_session_ui_f2() {
  return QMetaObject::invokeMethod(
      QCoreApplication::instance(),
      [] {
        if (auto *w = sessionWindow()) {
          w->activateWindow();
          w->setFocus();
          QTimer::singleShot(20, w, [w] { QTest::keyClick(w, Qt::Key_F2); });
        }
      },
      Qt::QueuedConnection);
}

#include "big_file_view.h"
#include "bridge.h"
#include <QAction>
#include <QCheckBox>
#include <QComboBox>
#include <QDialog>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLabel>
#include <QLineEdit>
#include <QSpinBox>
#include <array>
namespace {
std::array<std::atomic<int64_t>, 14> sessionDetails{};
std::atomic<uint64_t> sessionSearchHash{0};
/** Стабильный hash только собственного синтетического UI; текст документов не
 * читается. */
uint64_t sessionHash(const QByteArray &data) {
  uint64_t hash = 14695981039346656037ULL;
  for (auto c : data) {
    hash ^= uint8_t(c);
    hash *= 1099511628211ULL;
  }
  return hash;
}
} // namespace
/** Снимает текущую геометрию/порядок/каретку/режимы на GUI-потоке. */
extern "C" int ue_session_details_read() {
  sessionDetails[0] = 0;
  return QMetaObject::invokeMethod(
      QCoreApplication::instance(),
      [] {
        auto *w = sessionWindow();
        if (!w)
          return;
        auto *tabs = w->findChild<QTabWidget *>("document-tabs");
        if (!tabs)
          return;
        sessionDetails[1] = w->width();
        sessionDetails[2] = w->height();
        QByteArray order;
        for (int i = 0; i < tabs->count(); ++i) {
          order += tabs->tabText(i).toUtf8();
          order += '\n';
        }
        sessionDetails[3] = int64_t(sessionHash(order));
        sessionDetails[4] =
            int64_t(sessionHash(tabs->tabText(tabs->currentIndex()).toUtf8()));
        auto *editor = qobject_cast<ScintillaEditBase *>(tabs->currentWidget());
        if (auto *browse =
                dynamic_cast<uniedit::BigFileView *>(tabs->currentWidget()))
          editor = browse->wrappedEditor();
        sessionDetails[5] = editor ? editor->send(SCI_GETZOOM) : 0;
        sessionDetails[6] = editor ? editor->send(SCI_GETANCHOR) : -1;
        sessionDetails[7] = editor ? editor->send(SCI_GETCURRENTPOS) : -1;
        sessionDetails[8] = editor ? editor->send(SCI_GETFIRSTVISIBLELINE) : -1;
        sessionDetails[9] = editor ? editor->send(SCI_GETXOFFSET) : -1;
        int flags = 0;
        for (auto [id, bit] : {std::pair<int, int>{UE_ACTION_FOLLOW, 1},
                               {UE_ACTION_AUTOSCROLL, 2}})
          if (auto *action =
                  w->findChild<QAction *>(QStringLiteral("action-%1").arg(id));
              action && action->isChecked())
            flags |= bit;
        sessionDetails[10] = flags;
        auto *bar = w->findChild<QToolBar *>("command-toolbar");
        sessionDetails[11] = bar ? int(w->toolBarArea(bar)) : 0;
        sessionDetails[12] =
            w->findChild<QWidget *>("column-ruler")->isVisible();
        if (auto *format = w->findChild<QLabel *>("document-format"))
          sessionDetails[13] = int64_t(sessionHash(format->text().toUtf8()));
        sessionDetails[0] = 1;
      },
      Qt::QueuedConnection);
}
/** Возвращает номерное поле готового UI снимка; 0 — флаг готовности. */
extern "C" int64_t ue_session_detail(int i) {
  return i >= 0 && i < int(sessionDetails.size())
             ? sessionDetails[size_t(i)].load()
             : -1;
}
/** Меняет реальные окно/dock/toolbar и перетаскивает вкладки через QTabBar. */
extern "C" int ue_session_layout_change() {
  return QMetaObject::invokeMethod(
      QCoreApplication::instance(),
      [] {
        auto *w = sessionWindow();
        if (!w)
          return;
        // Размер с рамкой помещается и в рабочую область Windows CI 1024×768.
        w->resize(760, 560);
        if (auto *dock = w->findChild<QDockWidget *>("search-results-dock")) {
          w->addDockWidget(Qt::RightDockWidgetArea, dock);
          dock->hide();
        }
        if (auto *bar = w->findChild<QToolBar *>("command-toolbar"))
          w->addToolBar(Qt::BottomToolBarArea, bar);
        if (auto *tabs = w->findChild<QTabWidget *>("document-tabs");
            tabs && tabs->count() > 1) {
          tabs->tabBar()->moveTab(0, tabs->count() - 1);
          tabs->setCurrentIndex(0);
        }
        if (auto *tabs = w->findChild<QTabWidget *>("document-tabs"))
          if (auto *editor =
                  qobject_cast<ScintillaEditBase *>(tabs->currentWidget()))
            editor->send(SCI_SETZOOM, 3);
      },
      Qt::QueuedConnection);
}
/** Запоминает все параметры настоящего поискового диалога и закрывает его
 * отменой. */
extern "C" int ue_session_search_options(int change) {
  sessionSearchHash = 0;
  return QMetaObject::invokeMethod(
      QCoreApplication::instance(),
      [change] {
        auto *w = sessionWindow();
        if (!w)
          return;
        auto *dialog = w->findChild<QDialog *>("full-search-dialog");
        if (!dialog || !dialog->isVisible())
          return;
        QJsonObject values;
        for (auto *widget : dialog->findChildren<QWidget *>()) {
          const auto name = widget->objectName();
          if (name.isEmpty() || name.startsWith("qt_") ||
              widget->property("uniedit-transient").toBool())
            continue;
          if (auto *box = qobject_cast<QCheckBox *>(widget)) {
            if (change)
              box->toggle();
            values.insert(name, box->isChecked());
          } else if (auto *combo = qobject_cast<QComboBox *>(widget)) {
            if (change && combo->count() > 1)
              combo->setCurrentIndex(combo->count() - 1);
            values.insert(name, combo->currentText());
          } else if (auto *spin = qobject_cast<QSpinBox *>(widget)) {
            if (change)
              spin->setValue(47);
            values.insert(name, spin->value());
          } else if (auto *edit = qobject_cast<QLineEdit *>(widget);
                     edit && edit->property("uniedit-remember").toBool()) {
            if (change)
              edit->setText(QStringLiteral("/tmp/settings-аудит"));
            values.insert(name, edit->text());
          }
        }
        sessionSearchHash =
            sessionHash(QJsonDocument(values).toJson(QJsonDocument::Compact));
        dialog->reject();
      },
      Qt::QueuedConnection);
}
/** Возвращает hash всех опций либо 0 до готовности диалога. */
extern "C" uint64_t ue_session_search_hash() {
  return sessionSearchHash.load();
}
