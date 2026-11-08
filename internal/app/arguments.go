package app

import (
	"errors"
	"strings"
	"unicode/utf8"
)

var ErrArguments = errors.New("неверные аргументы запуска; справка: uniedit --help")

const (
	ExitOK        = 0
	ExitGUI       = 1
	ExitArguments = 2
)

type StartupMode uint8

const (
	StartupGUI StartupMode = iota
	StartupHelp
	StartupVersion
	StartupCheckRuntime
)

type StartupOptions struct {
	Mode     StartupMode
	ReadOnly bool
	Paths    []string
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
			case "--read-only":
				result.ReadOnly = true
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
