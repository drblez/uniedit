// Package command содержит закрытую грамматику пользовательских действий UniEdit.
package command

import (
	"context"
	"errors"
	"unicode/utf8"
)

// Kind — закрытый тип P1 команды; его значение не является shell программой.
type Kind string

const (
	// Find ищет следующее буквальное совпадение полного документа.
	Find Kind = "FIND"
	// Change заменяет следующее либо все буквальные совпадения.
	Change Kind = "CHANGE"
	// Locate переходит к исходной строке с нумерацией от 1.
	Locate Kind = "LOCATE"
	// Exclude скрывает совпадающие frozen visible строки.
	Exclude Kind = "EXCLUDE"
	// ResetExcluded снимает все ограничения видимости.
	ResetExcluded Kind = "RESET EXCLUDED"
	// Columns управляет только шкалой колонок.
	Columns Kind = "COLS"
	// Only добавляет пересечение буквальных условий полного root.
	Only Kind = "ONLY"
	// Context задаёт неотрицательный uint64 размер контекста.
	Context Kind = "CONTEXT"
)

// ColumnsMode задаёт переключение/включение/выключение только ruler overlay.
type ColumnsMode uint8

const (
	// ColumnsToggle переключает прежний режим.
	ColumnsToggle ColumnsMode = iota
	// ColumnsOn включает шкалу.
	ColumnsOn
	// ColumnsOff скрывает шкалу.
	ColumnsOff
)

// Command содержит типизированные literal параметры без регулярных выражений.
// Pattern/Replacement — owned UTF-8; Number — исходная строка либо размер контекста;
// All относится только CHANGE, Columns — только COLS. Неиспользуемые поля нулевые.
type Command struct {
	Kind                 Kind
	Pattern, Replacement string
	Number               uint64
	All                  bool
	Columns              ColumnsMode
}

// ErrSyntax означает закрытый отказ до выполнения любой части команды.
var ErrSyntax = errors.New("неверная команда")

// SyntaxError содержит только byte позицию; аргументы/текст не попадают в error.
type SyntaxError struct{ Offset uint64 }

// Error возвращает фиксированное безопасное сообщение без введённого текста.
func (e *SyntaxError) Error() string { return "неверная команда" }

// Unwrap позволяет распознать отказ грамматики через errors.Is.
func (e *SyntaxError) Unwrap() error { return ErrSyntax }

// Admission допускает bytes перед подготовкой tokens; ctx задаёт отмену,
// возвращённый release вызывается после Parse при любом исходе.
type Admission func(context.Context, uint64) (func(), error)

// Validate проверяет полный Command перед запуском; возвращает ErrSyntax либо nil.
func (c Command) Validate() error {
	if !utf8.ValidString(c.Pattern) || !utf8.ValidString(c.Replacement) {
		return ErrSyntax
	}
	switch c.Kind {
	case Find, Only, Exclude:
		if c.Pattern != "" && c.Replacement == "" && c.Number == 0 && !c.All && c.Columns == ColumnsToggle {
			return nil
		}
	case Change:
		if c.Pattern != "" && c.Number == 0 && c.Columns == ColumnsToggle {
			return nil
		}
	case Locate:
		if c.Number > 0 && c.Pattern == "" && c.Replacement == "" && !c.All && c.Columns == ColumnsToggle {
			return nil
		}
	case Context:
		if c.Pattern == "" && c.Replacement == "" && !c.All && c.Columns == ColumnsToggle {
			return nil
		}
	case ResetExcluded:
		if c.Pattern == "" && c.Replacement == "" && c.Number == 0 && !c.All && c.Columns == ColumnsToggle {
			return nil
		}
	case Columns:
		if c.Pattern == "" && c.Replacement == "" && c.Number == 0 && !c.All && c.Columns <= ColumnsOff {
			return nil
		}
	}
	return ErrSyntax
}
