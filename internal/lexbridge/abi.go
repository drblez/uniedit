// Package lexbridge ограничивает unsafe C ABI адаптером. Он не импортирует Qt.
// Native IDocument вызывает I/O только через потребителя текущего worker job.
package lexbridge

/*
#cgo pkg-config: uniedit-lex
#include "callbacks.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"runtime/cgo"
	"slices"
	"unsafe"

	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
)

type Status uint32

const (
	OK              Status = C.UE_LEX_OK
	Invalid         Status = C.UE_LEX_INVALID
	Cancelled       Status = C.UE_LEX_CANCELLED
	Stale           Status = C.UE_LEX_STALE
	IOFailure       Status = C.UE_LEX_IO
	Resource        Status = C.UE_LEX_RESOURCE
	NeedsContiguous Status = C.UE_LEX_NEEDS_CONTIGUOUS
	Failure         Status = C.UE_LEX_FAILURE
	Unsupported     Status = C.UE_LEX_UNSUPPORTED
	MaxPageBytes           = C.UE_LEX_MAX_PAGE
	MaxCacheBytes          = C.UE_LEX_MAX_CACHE
)

type Stream uint32

const (
	Source Stream = C.UE_LEX_SOURCE
	Styles Stream = C.UE_LEX_STYLES
	Lines  Stream = C.UE_LEX_LINES
	States Stream = C.UE_LEX_STATES
	Folds  Stream = C.UE_LEX_FOLDS
)

func (s Stream) Valid() bool { return s <= Folds }

type Error struct {
	Status Status
	cause  error
	trace  diagnostics.Trace
}

func (e *Error) Error() string {
	if e == nil {
		return "ошибка подсветки"
	}
	return fmt.Sprintf("ошибка подсветки (код %d)", e.Status)
}
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}
func (e *Error) DiagnosticTrace() diagnostics.Trace {
	if e == nil {
		return diagnostics.Trace{}
	}
	return e.trace
}
func (e *Error) WorkerErrorCode() string {
	if e == nil {
		return "InternalFailure"
	}
	switch e.Status {
	case Invalid:
		return "InvalidRequest"
	case Cancelled:
		if errors.Is(e.cause, context.DeadlineExceeded) {
			return "TimeLimit"
		}
		return "Cancelled"
	case Stale:
		return "StaleSource"
	case Resource:
		return "NoMemory"
	case NeedsContiguous, Unsupported:
		return "Incomplete"
	case Failure:
		return "InternalFailure"
	default:
		return ""
	}
}

// Check проверяет context и привязку к той же версии. Read/Write предоставляют
// ≤64 КиБ; данные C++ заимствованы только до возврата. Source нельзя изменять.
type IO interface {
	Check(context.Context) error
	Read(context.Context, Stream, uint64, []byte) (int, error)
	Write(context.Context, Stream, uint64, []byte) (int, error)
}
type Request = highlight.BaselineRequest
type Result = highlight.BaselineResult

func MinimumCacheBytes(pageBytes uint32) uint64 { return 128*1024 + 4*(uint64(pageBytes)+512) }
func languageID(language highlight.Language) (C.uint32_t, error) {
	switch language {
	case highlight.JSON:
		return C.UE_LEX_JSON, nil
	case highlight.XML:
		return C.UE_LEX_XML, nil
	default:
		return 0, &Error{Status: Unsupported}
	}
}

// Configuration копирует только закрытые compile-time свойства/wordlists;
// никакой native borrowed memory не возвращается вызывающему.
func Configuration(language highlight.Language) (highlight.Configuration, error) {
	id, err := languageID(language)
	if err != nil {
		return highlight.Configuration{}, err
	}
	expected, err := highlight.ConfigurationFor(language)
	if err != nil {
		return highlight.Configuration{}, err
	}
	var properties, words C.uint32_t
	if status := Status(C.ue_lex_config_counts(id, &properties, &words)); status != OK {
		return highlight.Configuration{}, &Error{Status: status}
	}
	if properties > 32 || words > 8 {
		return highlight.Configuration{}, &Error{Status: Invalid}
	}
	entry := func(kind C.uint32_t, index uint32) (string, error) {
		buffer := make([]byte, 1024)
		var written C.uint32_t
		status := Status(C.ue_lex_config_entry(id, kind, C.uint32_t(index), (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(buffer))), C.uint32_t(len(buffer)), &written))
		runtime.KeepAlive(buffer)
		if status != OK {
			return "", &Error{Status: status}
		}
		if uint64(written) > uint64(len(buffer)) {
			return "", &Error{Status: Invalid}
		}
		return string(buffer[:uint32(written)]), nil
	}
	got := highlight.Configuration{Language: language, Lexer: expected.Lexer, Version: expected.Version}
	for index := uint32(0); index < uint32(properties); index++ {
		name, err := entry(1, index)
		if err != nil {
			return got, err
		}
		value, err := entry(2, index)
		if err != nil {
			return got, err
		}
		got.Properties = append(got.Properties, highlight.Property{Name: name, Value: value})
	}
	for index := uint32(0); index < uint32(words); index++ {
		word, err := entry(3, index)
		if err != nil {
			return got, err
		}
		got.WordLists = append(got.WordLists, word)
	}
	if !slices.Equal(got.Properties, expected.Properties) || !slices.Equal(got.WordLists, expected.WordLists) {
		return highlight.Configuration{}, &Error{Status: Invalid}
	}
	return got, nil
}

// Run не означает Ready и не делает Sync/manifest за владельца job. Он выполняет
// свежий baseline Lex(0,length,0)→Fold и сбрасывает ограниченный native cache.
func Run(ctx context.Context, request Request, io IO) (Result, error) {
	if ctx == nil || io == nil || request.OperationID == 0 || request.GenerationID == 0 || request.Key.Validate() != nil || request.SourceBytes > math.MaxInt64 ||
		request.PageBytes == 0 || request.PageBytes > MaxPageBytes || request.CacheBytes < MinimumCacheBytes(request.PageBytes) || request.CacheBytes > MaxCacheBytes {
		return Result{}, &Error{Status: Invalid}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, &Error{Status: Cancelled, cause: err}
	}
	language, err := languageID(request.Key.Language)
	if err != nil {
		return Result{}, err
	}
	if _, err = Configuration(request.Key.Language); err != nil {
		return Result{}, err
	}
	state := &callbackState{ctx: ctx, io: io}
	handle := cgo.NewHandle(state)
	defer handle.Delete()
	callbacks := C.ue_lex_go_callbacks(C.uint64_t(handle))
	input := C.ue_lex_request{size: C.uint32_t(C.sizeof_ue_lex_request), major: C.UE_LEX_ABI_MAJOR, language: language, page_bytes: C.uint32_t(request.PageBytes),
		operation_id: C.uint64_t(request.OperationID), generation_id: C.uint64_t(request.GenerationID), source_bytes: C.uint64_t(request.SourceBytes), cache_bytes: C.uint64_t(request.CacheBytes)}
	output := C.ue_lex_result{size: C.uint32_t(C.sizeof_ue_lex_result), major: C.UE_LEX_ABI_MAJOR}
	status := Status(C.ue_lex_run(&input, &callbacks, &output))
	runtime.KeepAlive(state)
	if status != OK {
		return Result{}, &Error{Status: status, cause: state.cause, trace: state.trace}
	}
	if output.status != C.UE_LEX_OK || output.major != C.UE_LEX_ABI_MAJOR || output.operation_id != input.operation_id || output.generation_id != input.generation_id ||
		uint64(output.style_bytes) != request.SourceBytes || uint64(output.peak_cache_bytes) > request.CacheBytes || output.state_bytes != output.fold_bytes || output.lines == 0 ||
		uint64(output.lines) > math.MaxInt64/8 || uint64(output.state_bytes) != (uint64(output.lines)+1)*4 {
		return Result{}, &Error{Status: Invalid}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, &Error{Status: Cancelled, cause: err}
	}
	return Result{OperationID: uint64(output.operation_id), GenerationID: uint64(output.generation_id), Lines: uint64(output.lines), StyleBytes: uint64(output.style_bytes), StateBytes: uint64(output.state_bytes), FoldBytes: uint64(output.fold_bytes), PeakCacheBytes: uint64(output.peak_cache_bytes)}, nil
}

func StatusOf(err error) Status {
	if err == nil {
		return OK
	}
	var native *Error
	if errors.As(err, &native) && native != nil {
		return native.Status
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Cancelled
	}
	return IOFailure
}
