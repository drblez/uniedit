// go:build integration
#include "ScintillaEditBase.h"
#include <QApplication>
#include <QInputMethodEvent>
#include <QKeyEvent>
#include <QPointer>
#include <QTimer>
#include <algorithm>
#include <atomic>
#include <chrono>
#include <deque>
#include <vector>
#include <cstdio>
#ifdef Q_OS_WIN
#include <windows.h>
#endif

namespace {
/** Результаты синтетического ввода; текст и драйвер остаются на GUI-потоке. */
std::atomic<uint64_t> sent{0}, visible{0}, p95{0}, maximum{0}, stable{0}, matched{0};
std::atomic<uint64_t> dialogShown{0};
std::atomic<uint64_t> naturalFocus{0};
QPointer<QObject> driver;
/** stamp использует monotonic clock, независимо от перевода системных часов. */
uint64_t stamp() {
    return uint64_t(std::chrono::duration_cast<std::chrono::microseconds>(
        std::chrono::steady_clock::now().time_since_epoch()).count());
}
/** find находит только показанный editor handle, не скрытый draft. */
ScintillaEditBase *find(uint64_t handle) {
    for (auto *widget : QApplication::allWidgets())
        if (widget->objectName() == QStringLiteral("uniedit-editor-%1").arg(handle))
            return qobject_cast<ScintillaEditBase *>(widget);
    return nullptr;
}
/** TypingDriver измеряет от доставки клавиши до paint с её символом. Он не
 * вызывает Go handlers, ACK, Flush или установку текста напрямую. */
class TypingDriver final : public QObject {
    ScintillaEditBase *view_;
    QList<uint> characters_;
    QTimer timer_;
    size_t next_ = 0;
    int mode_;
    sptr_t document_;
    std::deque<uint64_t> waiting_, painted_;
    std::vector<uint64_t> delays_;
    bool eventFilter(QObject *, QEvent *event) override {
        if (event->type() == QEvent::Paint && !painted_.empty()) {
            auto frame = std::move(painted_);
            painted_.clear();
            // eventFilter вызывается ДО paintEvent. Отложенный callback
            // измеряет уже завершившийся paint, включая работу layout/шрифта.
            QTimer::singleShot(0, this, [this, frame = std::move(frame)] {
                const auto now = stamp();
                for (const auto input : frame)
                    delays_.push_back(now - input);
                auto sorted = delays_;
                std::sort(sorted.begin(), sorted.end());
                p95.store(sorted[(sorted.size() * 95 + 99) / 100 - 1]);
                maximum.store(sorted.back());
                stable.store(view_->send(SCI_GETDOCPOINTER) == document_);
                // Публикуем count последним, когда согласованы все метрики.
                visible.store(delays_.size());
            });
        }
        return false;
    }
  public:
    /** Создаёт paced GUI driver.
     * @param view Настоящий показанный Editor, заимствуется до удаления driver.
     * @param text Непустая последовательность одиночных печатных символов.
     * @param mode 0=Qt key, 1=IME commit, 2=Windows WM_CHAR.
     * @param interval Период доставки клавиш в мс; накопление ACK не замедляет driver. */
    TypingDriver(ScintillaEditBase *view, QString text, int mode, int interval)
        : QObject(view), view_(view), characters_(text.toUcs4()), mode_(mode),
          document_(view->send(SCI_GETDOCPOINTER)) {
        view_->viewport()->installEventFilter(this);
        // Фокус должен устанавливать само приложение при New/Open/смене вкладки.
        naturalFocus.store(view_->window()->focusWidget() == view_);
        QObject::connect(view_, &ScintillaEditBase::modified, this,
            [this](Scintilla::ModificationFlags type, Scintilla::Position,
                   Scintilla::Position, Scintilla::Position, const QByteArray &bytes,
                   Scintilla::Position, Scintilla::FoldLevel, Scintilla::FoldLevel) {
                if (!(int(type) & SC_MOD_INSERTTEXT)) return;
                const auto count = QString::fromUtf8(bytes).toUcs4().size();
                for (qsizetype i = 0; i < count && !waiting_.empty(); ++i) {
                    painted_.push_back(waiting_.front());
                    waiting_.pop_front();
                }
            });
        QObject::connect(&timer_, &QTimer::timeout, this, [this] {
            if (next_ == size_t(characters_.size())) { timer_.stop(); return; }
            const auto character = char32_t(characters_[qsizetype(next_++)]);
            const auto text = QString::fromUcs4(&character, 1);
            waiting_.push_back(stamp());
            sent.store(next_);
            if (mode_ == 1) {
                QInputMethodEvent event;
                event.setCommitString(text);
                QCoreApplication::sendEvent(view_, &event);
            } else if (mode_ == 2) {
#ifdef Q_OS_WIN
                // WM_CHAR проходит Windows QPA и native focus routing.
                // Это не проверка физической клавиатуры или конкретного IME ОС.
                view_->window()->activateWindow();
                for (const auto unit : text)
                    PostMessageW(HWND(view_->window()->winId()), WM_CHAR, unit.unicode(), 1);
#endif
            } else {
                QKeyEvent event(QEvent::KeyPress, Qt::Key_unknown, Qt::NoModifier, text);
                QCoreApplication::sendEvent(view_, &event);
            }
        });
        timer_.setTimerType(Qt::PreciseTimer);
        timer_.start(interval);
    }
};
}

/** Ставит тестовый paced driver на GUI-поток; возвращает только приём enqueue. */
extern "C" int ue_typing_start(uint64_t handle, const char *text, int mode, int interval) {
    const auto value = QString::fromUtf8(text);
    sent = 0; visible = 0; p95 = 0; maximum = 0; stable = 0; naturalFocus = 0;
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [=] {
        delete driver.data();
        if (auto *view = find(handle))
            driver = new TypingDriver(view, value, mode, interval);
    }, Qt::QueuedConnection);
}
/** Возвращает atomic численную метрику, не обращаясь к QWidget вне GUI-потока. */
extern "C" uint64_t ue_typing_field(int field) {
    switch (field) {
    case 0: return sent.load(); case 1: return visible.load(); case 2: return p95.load();
    case 3: return maximum.load(); case 4: return stable.load();
    case 6: return naturalFocus.load(); default: return matched.load();
    }
}

/** Снимает видимость Save As на GUI-потоке, не отвечая на панель. */
extern "C" int ue_typing_dialog() {
    dialogShown.store(0);
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [] {
        bool found = false;
        for (auto *widget : QApplication::allWidgets())
            if (widget->objectName() == QStringLiteral("uniedit-save-dialog") && widget->isVisible())
                found = true;
        dialogShown.store(found ? 1 : 2);
    }, Qt::QueuedConnection);
}
/** Возвращает последнюю atomic видимость Save As: 0 pending, 1 shown, 2 absent. */
extern "C" uint64_t ue_typing_dialog_state() { return dialogShown.load(); }
/** Проверяет небольшой oracle текста после GUI барьера, без clipboard/Go actions. */
extern "C" int ue_typing_match(uint64_t handle, const char *text) {
    const auto expected = QByteArray(text);
    matched = 0;
    return QMetaObject::invokeMethod(QCoreApplication::instance(), [=] {
        if (auto *view = find(handle)) {
            const auto length = view->send(SCI_GETLENGTH);
            if (length != expected.size()) return;
            const auto *data = reinterpret_cast<const char *>(view->send(SCI_GETRANGEPOINTER, 0, length));
            matched.store(QByteArray(data, qsizetype(length)) == expected ? 1 : 2);
        }
    }, Qt::QueuedConnection);
}

#ifdef Q_OS_WIN
/** Печатает только module/RVA, без памяти документа; исключение не поглощает. */
LONG CALLBACK nativeException(EXCEPTION_POINTERS *info) {
    if (info->ExceptionRecord->ExceptionCode != EXCEPTION_ACCESS_VIOLATION)
        return EXCEPTION_CONTINUE_SEARCH;
    void *frames[32]{};
    const auto count = CaptureStackBackTrace(0, 32, frames, nullptr);
    for (unsigned i = 0; i < count; ++i) {
        HMODULE module = nullptr;
        wchar_t path[512]{};
        if (GetModuleHandleExW(GET_MODULE_HANDLE_EX_FLAG_FROM_ADDRESS |
                              GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT,
                              reinterpret_cast<LPCWSTR>(frames[i]), &module)) {
            GetModuleFileNameW(module, path, 512);
            std::fprintf(stderr, "NATIVE_FRAME %ls+0x%llx\n", path,
                static_cast<unsigned long long>(reinterpret_cast<uintptr_t>(frames[i]) - reinterpret_cast<uintptr_t>(module)));
        }
    }
    return EXCEPTION_CONTINUE_SEARCH;
}
#endif
/** Включает исключительную диагностику только тестового Windows процесса. */
extern "C" void ue_typing_diagnostics() {
#ifdef Q_OS_WIN
    AddVectoredExceptionHandler(1, nativeException);
#endif
}
