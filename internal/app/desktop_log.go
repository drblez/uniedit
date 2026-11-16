package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"runtime"
	"sync"
	"sync/atomic"

	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopLogLimit — размер uniedit.log, после которого файл переименовывается
// в uniedit.log.1 и запись продолжается в новый файл.
const desktopLogLimit = 16 << 20

// desktopLogQueue — число строк, ожидающих записи; при переполнении строки
// отбрасываются, а их число записывается следующей строкой.
const desktopLogQueue = 1024

// desktopLogWriter пишет строки журнала в отдельной горутине: медленный или
// зависший диск задерживает только её, а не цикл редактора.
type desktopLogWriter struct {
	lines   chan []byte
	dropped atomic.Uint64
	done    chan struct{}
	once    sync.Once
}

// Write копирует строку и ставит её в очередь без ожидания; при полной
// очереди строка отбрасывается и учитывается в dropped.
func (w *desktopLogWriter) Write(line []byte) (int, error) {
	select {
	case w.lines <- append([]byte(nil), line...):
	default:
		w.dropped.Add(1)
	}
	return len(line), nil
}

// close завершает очередь и дожидается записи принятых строк.
func (w *desktopLogWriter) close() {
	w.once.Do(func() { close(w.lines) })
	<-w.done
}

// run записывает строки в dir/uniedit.log с переименованием в uniedit.log.1
// при достижении desktopLogLimit. Ошибка файловой системы прекращает только запись.
func (w *desktopLogWriter) run(dir string) {
	defer close(w.done)
	path := filepath.Join(dir, "uniedit.log")
	var file *os.File
	var size int64
	defer func() {
		if file != nil {
			_ = file.Close()
		}
	}()
	for line := range w.lines {
		if dropped := w.dropped.Swap(0); dropped != 0 {
			line = append(fmt.Appendf(nil, "msg=\"строки журнала отброшены\" count=%d\n", dropped), line...)
		}
		if file != nil && size+int64(len(line)) > desktopLogLimit {
			_ = file.Close()
			file = nil
			_ = os.Rename(path, path+".1")
		}
		if file == nil {
			var err error
			if file, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
				file = nil
				continue
			}
			if info, err := file.Stat(); err == nil {
				size = info.Size()
			}
		}
		written, _ := file.Write(line)
		size += int64(written)
	}
}

// openDesktopLog возвращает журнал редактора в dir и функцию его закрытия.
// Пустой dir или ошибка создания каталога дают журнал без записи.
func openDesktopLog(dir string) (*slog.Logger, func()) {
	if dir == "" || os.MkdirAll(dir, 0o700) != nil {
		return slog.New(slog.NewTextHandler(io.Discard, nil)), func() {}
	}
	w := &desktopLogWriter{lines: make(chan []byte, desktopLogQueue), done: make(chan struct{})}
	go w.run(dir)
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug})), w.close
}

// desktopLogPaths распознаёт абсолютные пути Windows (C:\…, \\server\…) и Unix (/…).
var desktopLogPaths = regexp.MustCompile(`[A-Za-z]:[\\/][^\s"'<>|*?]*|\\\\[^\s"'<>|*?]+|(?:^|[\s"'(=])/[^\s"'<>|*?]+`)

// desktopLogError возвращает текст ошибки для журнала без чувствительных данных
// (FR-058): пути заменяются на <путь>, у ошибки разбора регулярного выражения
// остаётся только код, без образца поиска.
func desktopLogError(err error) string {
	if err == nil {
		return ""
	}
	var parse *syntax.Error
	if errors.As(err, &parse) {
		return "регулярное выражение: " + string(parse.Code)
	}
	text := desktopLogPaths.ReplaceAllString(err.Error(), "<путь>")
	// Проверка источника скрывает причину в Error; RemoteError содержит
	// только допустимый код и числовые идентификаторы запроса.
	var remote *worker.RemoteError
	if errors.As(err, &remote) {
		text += "; " + remote.Error()
	}
	// Для перехваченной panic в журнал идут стек (функция, файл, строка) и текст
	// ошибки среды выполнения Go: без них место panic по журналу не установить.
	// Иная причина panic может содержать данные пользователя и не пишется.
	var failure *Error
	if errors.As(err, &failure) && failure.Code == PanicFailure {
		var fault runtime.Error
		if errors.As(failure.cause, &fault) {
			text += "; " + fault.Error()
		}
		for _, frame := range failure.Stack {
			text += fmt.Sprintf("; %s %s:%d", frame.Function, frame.File, frame.Line)
		}
	}
	return text
}

// desktopLogResult записывает исход задания цикла редактора: вид задания,
// номер действия, документ, длительность, исход и ошибку.
func desktopLogResult(log *slog.Logger, result desktopResult) {
	kind := "action"
	switch {
	case result.job.frame != nil:
		kind = "edit"
	case result.job.action == desktopInitialize:
		kind = "initialize"
	case result.job.action == 0 && result.job.resultRequest == nil && result.job.exportFallback == nil:
		kind = "open"
	}
	attrs := []any{"job", kind, "action", result.job.action, "document", uint64(result.event.DocumentID),
		"outcome", result.event.Kind, "duration", result.event.Duration}
	if result.failure == nil {
		// Тики наблюдения и индекса идут каждые 250 мс и без ошибки журнал не нагружают.
		if result.job.action != desktopFollowTick && result.job.action != desktopIndexTick {
			log.Debug("задание", attrs...)
		}
		return
	}
	attrs = append(attrs, "error", desktopLogError(result.failure))
	if result.event.NativeTimeoutCommand != 0 {
		attrs = append(attrs, "native_command", result.event.NativeTimeoutCommand)
	}
	if result.event.NativeFailureStatus != 0 {
		attrs = append(attrs, "native_status", result.event.NativeFailureStatus)
	}
	level := slog.LevelWarn
	if result.event.Kind == "Failed" {
		level = slog.LevelError
	}
	log.Log(context.Background(), level, "задание", attrs...)
}

// desktopLogWorkers записывает изменения состояния workers относительно
// previous: запуск, готовность, выход, зависание и долгий шаг. Возвращает
// текущие снимки для следующего сравнения.
func desktopLogWorkers(log *slog.Logger, pool *worker.Pool, previous []worker.SupervisorSnapshot) []worker.SupervisorSnapshot {
	if pool == nil {
		return previous
	}
	snapshots := pool.Snapshots()
	current := snapshots[:]
	for i, state := range current {
		var old worker.SupervisorSnapshot
		if i < len(previous) {
			old = previous[i]
		}
		// Смена фазы на каждой операции журнал не нагружает: пишутся только запуск,
		// готовность, выход, зависание и долгий шаг.
		if state.PID == old.PID && state.Ready == old.Ready && state.Alive == old.Alive && state.Stalled == old.Stalled &&
			state.IO.Overdue == old.IO.Overdue {
			continue
		}
		level := slog.LevelDebug
		if state.Stalled || state.IO.Overdue || !state.Alive {
			level = slog.LevelWarn
		}
		log.Log(context.Background(), level, "worker", "slot", i, "role", string(state.Role), "pid", state.PID,
			"ready", state.Ready, "alive", state.Alive, "stalled", state.Stalled, "overdue", state.IO.Overdue,
			"phase", string(state.IO.Phase), "io_kind", state.IO.Kind, "outcome", state.IO.Outcome)
	}
	return current
}
