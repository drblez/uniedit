package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/launch"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/update"
)

// main первой операцией закрепляет исходный поток для QApplication и завершает процесс кодом run.
func main() {
	// Самая первая операция main: QApplication и вся жизнь QWidget на M0.
	runtime.LockOSThread()
	os.Exit(run(os.Args[1:]))
}

// version переопределяется поставочной сборкой через -ldflags -X.
var version = "0.1.0-dev"

// run разбирает CLI без shell, обслуживает help/version и ограждает lifecycle UI безопасным Guard.
func run(arguments []string) int {
	options, err := app.ParseArguments(arguments)
	if err != nil {
		fmt.Fprintln(os.Stderr, app.ErrArguments)
		return app.ExitArguments
	}
	switch options.Mode {
	case app.StartupHelp:
		fmt.Fprintln(os.Stdout, `UniEdit
Использование: uniedit [--wait] [--read-only] [--browse] [--index] [--memory=МиБ] [--] [файл ...]
  --wait       Открыть отдельный временный сеанс и ждать закрытия окна
  -multiInst, -nosession
               Синонимы --wait для команд в стиле Notepad++
  --index      Построить необязательный индекс после первого экрана
  --browse     Просмотр без автономной копии; доступно наблюдение за файлом
  --read-only  Открывать только для чтения
  --memory=МиБ Предел памяти редактора, по умолчанию 4096; сверх него документ
               правится и просматривается по частям
  --           Завершить разбор опций
  --help       Показать справку
  --version    Показать версию`)
		return app.ExitOK
	case app.StartupVersion:
		fmt.Fprintln(os.Stdout, "UniEdit "+version)
		return app.ExitOK
	}
	err = app.Guard(0, app.Open, func() error { return runUI(options) })
	if err != nil {
		fmt.Fprintln(os.Stderr, "UniEdit: ошибка запуска или завершения интерфейса")
		return app.ExitGUI
	}
	return app.ExitOK
}

// runUI связывает Qt event loop на M0 с отдельным Go controller/worker lifecycle,
// дожидаясь штатного shutdown до освобождения Application.
func runUI(options app.StartupOptions) (result error) {
	var installer *update.Installer
	exited := false
	defer func() {
		if installer == nil {
			return
		}
		if exited && result == nil {
			result = installer.Start()
			if result == nil {
				return
			}
			update.NotifyLaunchFailure()
		}
		result = errors.Join(result, installer.Discard())
	}()
	// Bootstrap процесса до QWidget: только имя собственного бинаря и стартовый
	// каталог. Пользовательские файлы после этого обслуживает изолированный worker.
	base, err := os.Getwd()
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	workerName := "uniedit-worker"
	if runtime.GOOS == "windows" {
		workerName += ".exe"
	}
	desktop := app.DesktopOptions{Startup: options, BasePath: base, WorkerExecutable: filepath.Join(filepath.Dir(executable), workerName), MemoryLimitBytes: options.MemoryLimitBytes}
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		desktop.UpdateVersion = version
		desktop.InstallUpdate = func(ready *update.Installer) { installer = ready }
	}
	// Журнал редактора лежит в каталоге журналов ОС; без каталога журнал не ведётся.
	if paths, err := platform.DefaultPaths(runtime.GOOS, os.Getenv("HOME"), os.Getenv("LOCALAPPDATA"), os.Getenv("XDG_STATE_HOME"), os.Getenv("XDG_CACHE_HOME")); err == nil {
		desktop.LogPath = paths.Logs
		desktop.StatePath = paths.State
	}
	if options.Wait {
		// Worker открывает State без symlink, включая компоненты пути к TMPDIR.
		tempRoot, err := filepath.Abs(os.TempDir())
		if err != nil {
			return err
		}
		tempRoot, err = filepath.EvalSymlinks(tempRoot)
		if err != nil {
			return err
		}
		sessionDir, err := os.MkdirTemp(tempRoot, "uniedit-session-")
		if err != nil {
			return err
		}
		defer func() {
			// После ошибки сохраняем данные для восстановления. Штатный выход
			// уже подтвердил закрытие Qt и всех workers, включая владельца State.
			if exited && result == nil {
				result = os.RemoveAll(sessionDir)
			}
		}()
		// Worker сам создаёт State с приватной ACL на Windows и правами 0700 на Unix.
		desktop.StatePath = filepath.Join(sessionDir, "state")
		desktop.LogPath = filepath.Join(sessionDir, "logs")
	} else if options.Mode == app.StartupGUI && runtime.GOOS == "windows" {
		request, err := (launch.Request{Paths: options.Paths, ReadOnly: options.ReadOnly, Browse: options.Browse}).Absolute(base)
		if err != nil {
			return err
		}
		server, forwarded, err := launch.Start(context.Background(), desktop.StatePath, request)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, server.Close()) }()
		if forwarded {
			return nil
		}
		desktop.LaunchRequests = server.Requests()
	}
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
		failure := app.Guard(0, app.Shutdown, func() error {
			if options.Mode == app.StartupCheckRuntime {
				return native.Quit()
			}
			return app.RunDesktop(ctx, native, desktop)
		})
		failure = errors.Join(failure, native.Quit())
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
	exited = true
	return nil
}
