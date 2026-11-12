#include "ScintillaEditBase.h"
#include <QApplication>
#include <QKeyEvent>
#include <QScopeGuard>
#include <QtTest/QTest>

/** Открывает только базовый обработчик, как при replay очереди Editor. */
class ReplayView final : public ScintillaEditBase {
  public:
    using ScintillaEditBase::keyPressEvent;
};
/** Проверяет сохранённые клавиши при изменившемся физическом состоянии Ctrl/Shift. */
class KeyModifiersTest final : public QObject {
    Q_OBJECT
  private slots:
    /** Поздний Ctrl не превращает сохранённый Backspace в удаление слова. */
    void laterControlDoesNotChangeEarlierBackspace() {
        ReplayView view;
        view.send(SCI_SETTEXT, 0, reinterpret_cast<sptr_t>("abc"));
        view.send(SCI_SETEMPTYSELECTION, 3);
        QTest::keyPress(&view, Qt::Key_F24, Qt::ControlModifier);
        const auto release = qScopeGuard([&] { QTest::keyRelease(&view, Qt::Key_F24, Qt::ControlModifier); });
        QVERIFY(QApplication::keyboardModifiers() & Qt::ControlModifier);
        QKeyEvent earlier(QEvent::KeyPress, Qt::Key_Backspace, Qt::NoModifier);
        view.keyPressEvent(&earlier);
        QCOMPARE(view.send(SCI_GETLENGTH), sptr_t(2));
    }
    /** Поздний Shift не превращает сохранённую стрелку в выделение. */
    void laterShiftDoesNotExtendEarlierArrow() {
        ReplayView view;
        view.send(SCI_SETTEXT, 0, reinterpret_cast<sptr_t>("abc"));
        view.send(SCI_SETEMPTYSELECTION, 0);
        QTest::keyPress(&view, Qt::Key_F24, Qt::ShiftModifier);
        const auto release = qScopeGuard([&] { QTest::keyRelease(&view, Qt::Key_F24, Qt::ShiftModifier); });
        QVERIFY(QApplication::keyboardModifiers() & Qt::ShiftModifier);
        QKeyEvent earlier(QEvent::KeyPress, Qt::Key_Right, Qt::NoModifier);
        view.keyPressEvent(&earlier);
        QCOMPARE(view.send(SCI_GETCURRENTPOS), sptr_t(1));
        QCOMPARE(view.send(SCI_GETANCHOR), sptr_t(1));
    }
    /** Поздний Ctrl не подавляет уже набранный русский символ. */
    void laterControlDoesNotSuppressEarlierText() {
        ReplayView view;
        view.send(SCI_SETCODEPAGE, SC_CP_UTF8);
        QTest::keyPress(&view, Qt::Key_F24, Qt::ControlModifier);
        const auto release = qScopeGuard([&] { QTest::keyRelease(&view, Qt::Key_F24, Qt::ControlModifier); });
        QKeyEvent earlier(QEvent::KeyPress, Qt::Key_unknown, Qt::NoModifier, QStringLiteral("я"));
        view.keyPressEvent(&earlier);
        QCOMPARE(view.send(SCI_GETLENGTH), sptr_t(2));
    }
};
QTEST_MAIN(KeyModifiersTest)
#include "key_modifiers_test.moc"
