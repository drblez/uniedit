// Package app объединяет пользовательские действия и управляемые операции.
package app

import (
	"errors"
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
)

// ErrInvalid — неверный переход/параметр; ErrTerminal — повтор завершения;
// ErrPublished запрещает объявлять отмену уже опубликованного внешнего эффекта.
var (
	ErrInvalid   = errors.New("недопустимое состояние операции")
	ErrTerminal  = errors.New("операция уже завершается или завершена")
	ErrPublished = errors.New("публикация не может быть отменена задним числом")
)

// ErrorCode — безопасный закрытый код диагностики, без текста исходной ошибки.
// InternalFailure — внутренний отказ, ResourceFailure — ресурсный, IOStalled —
// неподтверждённый I/O owner, RecoveryRequired — нужен разбор состояния,
// TimeLimit — превышен вычислительный срок, PanicFailure — перехвачена panic.
type ErrorCode string

// InternalFailure/ResourceFailure классифицируют внутренний/ресурсный отказ;
// IOStalled удерживает неизвестного I/O owner, RecoveryRequired — спорную
// публикацию, TimeLimit — вычислительный budget, PanicFailure — перехваченную panic.
const (
	InternalFailure  ErrorCode = "InternalFailure"
	ResourceFailure  ErrorCode = "ResourceFailure"
	IOStalled        ErrorCode = "IOStalled"
	RecoveryRequired ErrorCode = "RecoveryRequired"
	TimeLimit        ErrorCode = "TimeLimit"
	PanicFailure     ErrorCode = "PanicFailure"
)

// Valid сообщает, входит ли code в закрытый набор безопасных кодов.
// Возвращает false для пустого или неизвестного значения; состояние не меняет.
func (code ErrorCode) Valid() bool {
	return code == InternalFailure || code == ResourceFailure || code == IOStalled || code == RecoveryRequired || code == TimeLimit || code == PanicFailure
}

// StackFrame — безопасный runtime кадр diagnostics.StackFrame без аргументов
// и абсолютных путей; Function/File ограничены по длине CaptureTrace.
type StackFrame = diagnostics.StackFrame

// Error не выводит исходную причину: PathError и текст panic могут содержать данные.
// Unwrap сохраняет errors.Is/As; журналы используют только Code/ID/Kind/Stack.
type Error struct {
	// Code/OperationID/Kind — безопасный код и численные bindings операции.
	Code        ErrorCode
	OperationID uint64
	Kind        Kind
	// Stack — копия runtime кадров, cause — скрытая исходная причина.
	Stack []StackFrame
	cause error
	// trace — immutable диагностический стек, не собираемый из Error() причины.
	trace diagnostics.Trace
}

// Error возвращает безопасное описание code/kind/ID без текста cause.
// Для nil receiver возвращает фиксированную строку неизвестной ошибки.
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

// Unwrap возвращает исходную причину для errors.Is/As либо nil для nil receiver.
// Полученную ошибку нельзя напрямую отправлять в диагностический журнал.
func (err *Error) Unwrap() error {
	if err == nil {
		return nil
	}
	return err.cause
}

// DiagnosticCode возвращает код из allowlist; nil или неверный Code даёт InternalFailure.
func (err *Error) DiagnosticCode() string {
	if err == nil || !err.Code.Valid() {
		return string(InternalFailure)
	}
	return string(err.Code)
}

// DiagnosticTrace возвращает безопасный runtime trace, для nil — пустой Trace.
// Внешний текст cause не преобразуется в кадры стека.
func (err *Error) DiagnosticTrace() diagnostics.Trace {
	if err == nil {
		return diagnostics.Trace{}
	}
	return err.trace
}

// NewError связывает code с числовым operationID, видом kind и заимствованной cause.
// Возвращает новый Error без захвата стека. Причина доступна через Unwrap,
// но Error() её не выводит; корректность code/kind проверяют потребители.
func NewError(code ErrorCode, operationID uint64, kind Kind, cause error) *Error {
	return &Error{Code: code, OperationID: operationID, Kind: kind, cause: cause}
}

// Guard ограничивает последствия паники текущей операцией и сохраняет безопасный стек.
// Значения аргументов и абсолютные пути исходников в стек не записываются.
// Guard принимает operationID/kind для безопасной привязки отказа и обязательный
// action. Возвращает ошибку action, ErrInvalid для nil callback либо Error
// PanicFailure с runtime стеком при panic. Значение panic скрыто в cause,
// изменения action автоматически не откатываются; вызывающий обследует их исход.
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
