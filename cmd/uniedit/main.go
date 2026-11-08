package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

func main() {
	// Самая первая операция main: QApplication и вся жизнь QWidget на M0.
	runtime.LockOSThread()
	os.Exit(run(os.Args[1:]))
}

func run(arguments []string) int {
	checkRuntime := false
	if len(arguments) > 0 {
		if len(arguments) == 1 && arguments[0] == "--help" {
			fmt.Fprintln(os.Stdout, "UniEdit\nИспользование: uniedit [--check-runtime]")
			return 0
		}
		if len(arguments) != 1 || arguments[0] != "--check-runtime" {
			fmt.Fprintln(os.Stderr, "Неподдерживаемые аргументы; справка: uniedit --help")
			return 2
		}
		checkRuntime = true
	}
	err := app.Guard(0, app.Open, func() error { return runUI(checkRuntime) })
	if err != nil {
		// Конкретный текст panic и C++ what() не выводятся.
		fmt.Fprintln(os.Stderr, "UniEdit: ошибка запуска или завершения интерфейса")
		return 1
	}
	return 0
}

func runUI(checkRuntime bool) (result error) {
	if _, err := qt.QueryABI(); err != nil {
		return err
	}
	native, err := qt.NewApplication()
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, native.Dispose()) }()
	if err = native.Show(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		failure := app.Guard(0, app.Shutdown, func() error { return receiveApplication(ctx, native, checkRuntime) })
		if failure != nil {
			_ = native.Quit()
		}
		finished <- failure
	}()
	code, execErr := native.Run()
	cancel()
	receiveErr := <-finished
	if execErr != nil || receiveErr != nil {
		return errors.Join(execErr, receiveErr)
	}
	if code != 0 {
		return &qt.Error{Status: qt.Exception}
	}
	return nil
}

// Только transport poll: эта горутина не обращается к QWidget/файлам и не ждёт I/O.
// Domain actions документов подключаются поверх этого lifecycle в US1.
func receiveApplication(ctx context.Context, native *qt.Application, checkRuntime bool) error {
	ticker := time.NewTicker(8 * time.Millisecond)
	defer ticker.Stop()
	if checkRuntime {
		return native.Quit()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			for count := 0; count < qt.QueueCapacity; count++ {
				event, ok, err := native.Poll()
				if err != nil {
					return err
				}
				if !ok {
					break
				}
				if event.Payload != 0 {
					if err = qt.FreePayload(event.Payload); err != nil {
						return err
					}
				}
				if event.Kind == qt.ActionEvent && event.View == 0 && event.DocumentID == 0 && event.Arg0 == qt.CloseAction {
					return native.Quit()
				}
			}
		}
	}
}
