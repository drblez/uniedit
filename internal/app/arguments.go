package app

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ErrArguments — неверные аргументы запуска; справка: uniedit --help.
var ErrArguments = errors.New("неверные аргументы запуска; справка: uniedit --help")

// ExitOK=0 означает штатное завершение, ExitGUI=1 — отказ UI lifecycle,
// ExitArguments=2 — синтаксис CLI; пользовательские данные в exit code не входят.
const (
	ExitOK        = 0
	ExitGUI       = 1
	ExitArguments = 2
)

// StartupMode выбирает GUI либо самостоятельные help/version/runtime probe,
// не смешиваемые с путями/обычными опциями открытия.
type StartupMode uint8

// StartupGUI запускает редактор; StartupHelp печатает справку, StartupVersion
// версию без GUI, StartupCheckRuntime создаёт/закрывает Qt для проверки поставки.
const (
	StartupGUI StartupMode = iota
	StartupHelp
	StartupVersion
	StartupCheckRuntime
)

// StartupOptions содержит Mode, глобальный ReadOnly запрет записи, Browse
// без автономной базы, явный Index после первого экрана и owned Paths CLI
// в исходном порядке. ParseArguments не открывает файлы и не исполняет shell.
type StartupOptions struct {
	Mode     StartupMode
	ReadOnly bool
	// Browse открывает SourceRoot без обязательной автономной копии и Edit.
	Browse bool
	// Index явно запрашивает необязательный bounded индекс после первого экрана.
	Index bool
	// Wait запускает отдельный временный сеанс и ждёт закрытия его окна.
	Wait bool
	// MemoryLimitBytes — заданный --memory=<МиБ> предел памяти редактора;
	// ноль выбирает значение по умолчанию worker.DefaultMemoryLimit.
	MemoryLimitBytes uint64
	Paths            []string
}

// ParseArguments не обращается к диску и не интерпретирует имена через shell.
// -- завершает разбор опций, --read-only применяется ко всем запрошенным файлам.
// Help/version/runtime check — самостоятельные режимы, ошибка синтаксиса даёт 2.
func ParseArguments(arguments []string) (StartupOptions, error) {
	var result StartupOptions
	if len(arguments) == 1 {
		switch arguments[0] {
		case "--help":
			result.Mode = StartupHelp
			return result, nil
		case "--version":
			result.Mode = StartupVersion
			return result, nil
		case "--check-runtime":
			result.Mode = StartupCheckRuntime
			return result, nil
		}
	}
	options := true
	for _, argument := range arguments {
		if options {
			switch argument {
			case "--":
				options = false
				continue
			case "--index":
				result.Index = true
				continue
			case "--browse":
				result.Browse = true
				continue
			case "--read-only":
				result.ReadOnly = true
				continue
			case "--wait", "-multiInst", "-nosession":
				result.Wait = true
				continue
			}
			if value, found := strings.CutPrefix(argument, "--memory="); found {
				mebibytes, err := strconv.ParseUint(value, 10, 64)
				if err != nil || mebibytes == 0 || mebibytes > math.MaxUint64>>20 {
					return StartupOptions{}, ErrArguments
				}
				result.MemoryLimitBytes = mebibytes << 20
				continue
			}
			if strings.HasPrefix(argument, "-") {
				return StartupOptions{}, ErrArguments
			}
		}
		if argument == "" || !utf8.ValidString(argument) || strings.ContainsRune(argument, 0) {
			return StartupOptions{}, ErrArguments
		}
		result.Paths = append(result.Paths, argument)
	}
	return result, nil
}
