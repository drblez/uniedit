package platform

import (
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"path/filepath"
)

// StatePaths содержит нормализованные различные State и Cache каталоги
// для платформы. Фактическое размещение derived файлов выбирает coordinator.
// Logs — каталог журнала редактора вне State: State создаётся worker с private
// правами, и каталог журнала внутри него, созданный раньше, ломал эту проверку.
type StatePaths struct{ State, Cache, Logs string }

// DefaultPaths получает окружение явно; Getwd/проверки диска здесь не выполняются.
func DefaultPaths(system, home, localAppData, xdgState, xdgCache string) (StatePaths, error) {
	var paths StatePaths
	switch system {
	case "linux":
		if xdgState == "" {
			xdgState = filepath.Join(home, ".local", "state")
		}
		if xdgCache == "" {
			xdgCache = filepath.Join(home, ".cache")
		}
		paths = StatePaths{filepath.Join(xdgState, "uniedit"), filepath.Join(xdgCache, "uniedit"), filepath.Join(xdgState, "uniedit-logs")}
	case "darwin":
		paths = StatePaths{filepath.Join(home, "Library", "Application Support", "UniEdit"), filepath.Join(home, "Library", "Caches", "UniEdit"), filepath.Join(home, "Library", "Logs", "UniEdit")}
	case "windows":
		paths = StatePaths{filepath.Join(localAppData, "UniEdit", "state"), filepath.Join(localAppData, "UniEdit", "cache"), filepath.Join(localAppData, "UniEdit", "logs")}
	default:
		return StatePaths{}, ErrInvalid
	}
	state, err := source.NormalizePath("", paths.State)
	if err != nil {
		return StatePaths{}, ErrInvalid
	}
	cache, err := source.NormalizePath("", paths.Cache)
	if err != nil || state == cache {
		return StatePaths{}, ErrInvalid
	}
	logs, err := source.NormalizePath("", paths.Logs)
	if err != nil {
		return StatePaths{}, ErrInvalid
	}
	return StatePaths{state, cache, logs}, nil
}

// objectFilename формирует закрытое имя из kind/ID/generation без пользовательских компонентов пути.
func objectFilename(name ObjectName) string {
	return fmt.Sprintf("%s-%016x-%016x.bin", name.Kind, name.ID, name.Generation)
}
