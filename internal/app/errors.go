// Package app объединяет пользовательские действия и управляемые операции.
package app

import (
	"errors"
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
)

var (
	ErrInvalid   = errors.New("недопустимое состояние операции")
	ErrTerminal  = errors.New("операция уже завершается или завершена")
	ErrPublished = errors.New("публикация не может быть отменена задним числом")
)

type ErrorCode string

const (
	InternalFailure  ErrorCode = "InternalFailure"
	ResourceFailure  ErrorCode = "ResourceFailure"
	IOStalled        ErrorCode = "IOStalled"
	RecoveryRequired ErrorCode = "RecoveryRequired"
	TimeLimit        ErrorCode = "TimeLimit"
	PanicFailure     ErrorCode = "PanicFailure"
)

func (code ErrorCode) Valid() bool {
	return code == InternalFailure || code == ResourceFailure || code == IOStalled || code == RecoveryRequired || code == TimeLimit || code == PanicFailure
}

type StackFrame = diagnostics.StackFrame

// Error не выводит исходную причину: PathError и текст panic могут содержать данные.
// Unwrap сохраняет errors.Is/As; журналы используют только Code/ID/Kind/Stack.
type Error struct {
	Code        ErrorCode
	OperationID uint64
	Kind        Kind
	Stack       []StackFrame
	cause       error
	trace       diagnostics.Trace
}

func (err *Error) Error() string {
	if err == nil {
		return "неизвестная ошибка операции"
	}
	kind, code := err.Kind, err.Code
	if !kind.Valid() {
		kind = "Unknown"
	}
	if !code.Valid() {
		code = InternalFailure
	}
	return fmt.Sprintf("ошибка операции %s: %s (ID %d)", kind, code, err.OperationID)
}

func (err *Error) Unwrap() error {
	if err == nil {
		return nil
	}
	return err.cause
}

func (err *Error) DiagnosticCode() string {
	if err == nil || !err.Code.Valid() {
		return string(InternalFailure)
	}
	return string(err.Code)
}

func (err *Error) DiagnosticTrace() diagnostics.Trace {
	if err == nil {
		return diagnostics.Trace{}
	}
	return err.trace
}

func NewError(code ErrorCode, operationID uint64, kind Kind, cause error) *Error {
	return &Error{Code: code, OperationID: operationID, Kind: kind, cause: cause}
}

// Guard ограничивает последствия паники текущей операцией и сохраняет безопасный стек.
// Значения аргументов и абсолютные пути исходников в стек не записываются.
func Guard(operationID uint64, kind Kind, action func() error) (err error) {
	if action == nil {
		return ErrInvalid
	}
	defer func() {
		if value := recover(); value != nil {
			cause, ok := value.(error)
			if !ok {
				cause = errors.New("значение паники скрыто")
			}
			failure := NewError(PanicFailure, operationID, kind, cause)
			failure.trace = diagnostics.CaptureTrace(2)
			failure.Stack = failure.trace.Frames()
			err = failure
		}
	}()
	return action()
}
