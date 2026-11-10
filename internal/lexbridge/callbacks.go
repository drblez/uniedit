package lexbridge

/*
#include "bridge.h"
*/
import "C"

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
	"io"
	"math"
	"runtime/cgo"
	"unsafe"
)

// callbackState удерживает ctx/io синхронного Run, первую cause и безопасный
// trace panic; cgo.Handle действителен лишь до возврата native lex.
type callbackState struct {
	ctx   context.Context
	io    IO
	cause error
	trace diagnostics.Trace
}

// check сохраняет прежнюю cause, проверяет ctx и immutable версию через IO.Check.
func (s *callbackState) check() error {
	if s.cause != nil {
		return s.cause
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return s.io.Check(s.ctx)
}

// failed сохраняет первую cause и переводит её в закрытый native lex status.
func (s *callbackState) failed(err error) C.uint32_t {
	if s.cause == nil {
		s.cause = err
	}
	return C.uint32_t(StatusOf(err))
}

// boundary ловит panic callback до пересечения C ABI, сохраняет безопасный
// Trace при известном state и выставляет Failure без вывода значения panic.
func boundary(state **callbackState, status *C.uint32_t) {
	if recover() != nil {
		if *state != nil {
			(*state).cause = &Error{Status: Failure}
			(*state).trace = diagnostics.CaptureTrace(2)
		}
		*status = C.UE_LEX_FAILURE
	}
}

//export ue_go_lex_check
func ue_go_lex_check(handle C.uint64_t) (status C.uint32_t) {
	var state *callbackState
	defer boundary(&state, &status)
	state = cgo.Handle(handle).Value().(*callbackState)
	if err := state.check(); err != nil {
		return state.failed(err)
	}
	return C.UE_LEX_OK
}

//export ue_go_lex_read
func ue_go_lex_read(handle C.uint64_t, stream C.uint32_t, offset C.uint64_t, out *C.uint8_t, length C.uint32_t, read *C.uint64_t) (status C.uint32_t) {
	var state *callbackState
	defer boundary(&state, &status)
	if read == nil {
		return C.UE_LEX_INVALID
	}
	*read = 0
	if !Stream(stream).Valid() || length == 0 || length > MaxPageBytes || out == nil || uint64(offset) > math.MaxInt64-uint64(length) {
		return C.UE_LEX_INVALID
	}
	state = cgo.Handle(handle).Value().(*callbackState)
	if err := state.check(); err != nil {
		return state.failed(err)
	}
	buffer := unsafe.Slice((*byte)(unsafe.Pointer(out)), int(length))
	count, err := state.io.Read(state.ctx, Stream(stream), uint64(offset), buffer)
	if count < 0 || count > len(buffer) {
		return state.failed(&Error{Status: Invalid})
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return state.failed(err)
	}
	*read = C.uint64_t(count)
	return C.UE_LEX_OK
}

//export ue_go_lex_write
func ue_go_lex_write(handle C.uint64_t, stream C.uint32_t, offset C.uint64_t, bytes *C.uint8_t, length C.uint32_t) (status C.uint32_t) {
	var state *callbackState
	defer boundary(&state, &status)
	if !Stream(stream).Valid() || Stream(stream) == Source || length == 0 || length > MaxPageBytes || bytes == nil || uint64(offset) > math.MaxInt64-uint64(length) {
		return C.UE_LEX_INVALID
	}
	state = cgo.Handle(handle).Value().(*callbackState)
	if err := state.check(); err != nil {
		return state.failed(err)
	}
	buffer := unsafe.Slice((*byte)(unsafe.Pointer(bytes)), int(length))
	count, err := state.io.Write(state.ctx, Stream(stream), uint64(offset), buffer)
	if err != nil {
		return state.failed(err)
	}
	if count != len(buffer) {
		return state.failed(io.ErrShortWrite)
	}
	return C.UE_LEX_OK
}
