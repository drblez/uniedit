// Package source определяет версии и чтение файлов независимо от представления.
package source

import (
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

var (
	// ErrInvalidPath — недопустимый локальный путь.
	ErrInvalidPath = errors.New("недопустимый локальный путь")
	// ErrOutsideScope — путь выходит за выбранный каталог.
	ErrOutsideScope = errors.New("путь выходит за выбранный каталог")
	// ErrSymlink — неявный переход по ссылке запрещён.
	ErrSymlink = errors.New("неявный переход по ссылке запрещён")
)

// NormalizePath не обращается к ОС: абсолютный base выдаёт проверенный инспектор.
// Командные метасимволы не запрещаются: путь никогда не передаётся оболочке.
func NormalizePath(base, input string) (string, error) {
	if input == "" || !utf8.ValidString(input) || strings.ContainsRune(input, 0) || strings.Contains(input, "://") ||
		strings.HasPrefix(input, `\\`) || strings.HasPrefix(input, "//") {
		return "", ErrInvalidPath
	}
	if filepath.IsAbs(input) {
		return filepath.Clean(input), nil
	}
	if !filepath.IsAbs(base) || strings.ContainsRune(base, 0) || !utf8.ValidString(base) {
		return "", ErrInvalidPath
	}
	return filepath.Join(base, input), nil
}

// WithinRoot — только лексическая проверка уже канонических путей инспектора.
// Она не заменяет закрепление directory handle и проверку ссылок в worker.
func WithinRoot(root, target string) bool {
	if !filepath.IsAbs(root) || !filepath.IsAbs(target) {
		return false
	}
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}
