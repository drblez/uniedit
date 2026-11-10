package platform

import (
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"path/filepath"
)

// StatePaths содержит нормализованные различные State и Cache каталоги
// для платформы. Фактическое размещение derived файлов выбирает coordinator.
type StatePaths struct{ State, Cache string }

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
		paths = StatePaths{filepath.Join(xdgState, "uniedit"), filepath.Join(xdgCache, "uniedit")}
	case "darwin":
		paths = StatePaths{filepath.Join(home, "Library", "Application Support", "UniEdit"), filepath.Join(home, "Library", "Caches", "UniEdit")}
	case "windows":
		paths = StatePaths{filepath.Join(localAppData, "UniEdit", "state"), filepath.Join(localAppData, "UniEdit", "cache")}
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
	return StatePaths{state, cache}, nil
}

// objectFilename формирует закрытое имя из kind/ID/generation без пользовательских компонентов пути.
func objectFilename(name ObjectName) string {
	return fmt.Sprintf("%s-%016x-%016x.bin", name.Kind, name.ID, name.Generation)
}
