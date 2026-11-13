// Package scripting исполняет явно выбранные Lua-команды без файловых и сетевых
// библиотек. Host владеет I/O и транзакцией; VM обменивается только порциями.
package scripting

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/arnodel/golua/lib/base"
	"github.com/arnodel/golua/lib/mathlib"
	"github.com/arnodel/golua/lib/stringlib"
	"github.com/arnodel/golua/lib/tablelib"
	"github.com/arnodel/golua/lib/utf8lib"
	rt "github.com/arnodel/golua/runtime"
)

const (
	// MaxSourceBytes — максимальный размер явно запускаемого Lua-исходника.
	MaxSourceBytes = 256 << 10
	// ChunkBytes — максимальная порция строкового аргумента editor API, в байтах.
	ChunkBytes = 64 << 10
	// MemoryBytes — предел учтённых VM выделений одного запуска, в байтах.
	MemoryBytes = 32 << 20
	// AdmissionBytes — резерв host для VM и её временных копий, в байтах.
	AdmissionBytes = 64 << 20
)

var (
	// ErrScript означает ошибку синтаксиса/исполнения без утечки исходника в журнал.
	ErrScript = errors.New("ошибка Lua-скрипта")
	// ErrResource означает превышение ресурса VM; документ должен остаться прежним.
	ErrResource = errors.New("превышен ресурс Lua-скрипта")
	// ErrAPI означает неизвестный или недопустимый вызов editor API.
	ErrAPI = errors.New("неверный вызов Lua editor API")
)

// Value — принадлежащее получателю скалярное значение API. Kind: s — Bytes,
// i — Integer, b — Boolean, 0 — nil. Строки сохраняют NUL и произвольные байты.
type Value struct {
	// Kind: 0 — nil, s — строка, i — integer, b — boolean; другие значения запрещены.
	Kind byte
	// Bytes удерживает строку только при Kind=s, включая NUL и недопустимые UTF-8 байты.
	Bytes string
	// Integer содержит signed 64-bit число только при Kind=i.
	Integer int64
	// Boolean содержит логическое значение только при Kind=b.
	Boolean bool
}

// String создаёт строковое значение из bytes без изменения данных.
// bytes заимствуется как неизменяемая строка; результат владеет ссылкой.
func String(bytes string) Value { return Value{Kind: 's', Bytes: bytes} }

// Bool создаёт булево значение v; результат не имеет побочных эффектов.
func Bool(v bool) Value { return Value{Kind: 'b', Boolean: v} }

// ScriptError сообщает только исходный номер строки без текста Lua/документа.
// Line имеет единицу в первой строке пользовательского файла; 0 означает отсутствие позиции.
type ScriptError struct {
	// Line — номер исходной строки с единицы; 0 при отсутствии позиции.
	Line int
}

// Error возвращает безопасное русское описание позиции ошибки; файлов не читает.
func (e *ScriptError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("ошибка Lua в строке %d", e.Line)
	}
	return ErrScript.Error()
}

// Unwrap сохраняет errors.Is(err,ErrScript) без исходной строки ошибки VM.
func (e *ScriptError) Unwrap() error { return ErrScript }

// Request — один вызов editor API. Name — фиксированное имя, Args — не более
// четырёх скаляров; строки ≤ChunkBytes. Host не удерживает Lua-объекты.
type Request struct {
	// Name — фиксированное имя операции, не более 64 байт.
	Name string
	// Args — до четырёх принадлежащих Go скаляров; строки не больше ChunkBytes.
	Args []Value
}

// Host выполняет запрос вне вычислительного участка VM. Call получает ctx
// отмены, request с принадлежащими Go данными и возвращает скаляры/ошибку.
// Изменения должны оставаться draft до успешного Run; I/O принадлежит host.
type Host interface {
	// Call исполняет request под ctx отмены вне VM; возвращает до четырёх
	// скаляров или ошибку без публикации незавершённой транзакции.
	Call(context.Context, Request) ([]Value, error)
}

// newRuntime загружает только безопасные вычислительные библиотеки.
func newRuntime() *rt.Runtime {
	r := rt.New(io.Discard, rt.WithRuntimeContext(rt.RuntimeContextDef{HardLimits: rt.RuntimeResources{Memory: MemoryBytes, Millis: 1000, Cpu: 8000000}}))
	base.Load(r)
	for _, name := range []string{"dofile", "loadfile", "load", "collectgarbage", "print", "warn", "getmetatable", "setmetatable"} {
		r.SetEnv(r.GlobalEnv(), name, rt.NilValue)
	}
	for _, lib := range []struct {
		name string
		load func(*rt.Runtime) (rt.Value, func())
	}{
		{"string", stringlib.LibLoader.Load}, {"table", tablelib.LibLoader.Load}, {"math", mathlib.LibLoader.Load}, {"utf8", utf8lib.LibLoader.Load},
	} {
		value, _ := lib.load(r)
		r.SetEnv(r.GlobalEnv(), lib.name, value)
	}
	return r
}

// scalar копирует поддерживаемый Lua скаляр после проверки размера.
func scalar(v rt.Value) (Value, error) {
	if v.IsNil() {
		return Value{}, nil
	}
	if s, ok := v.TryString(); ok {
		if len(s) > ChunkBytes {
			return Value{}, ErrAPI
		}
		return String(s), nil
	}
	if i, ok := v.TryInt(); ok {
		return Value{Kind: 'i', Integer: i}, nil
	}
	if b, ok := v.TryBool(); ok {
		return Bool(b), nil
	}
	return Value{}, ErrAPI
}

// luaValue создаёт ответ Lua; host обязан возвращать только известные Kind.
func luaValue(v Value) (rt.Value, error) {
	switch v.Kind {
	case 0:
		return rt.NilValue, nil
	case 's':
		if len(v.Bytes) <= ChunkBytes {
			return rt.StringValue(v.Bytes), nil
		}
	case 'b':
		return rt.BoolValue(v.Boolean), nil
	case 'i':
		return rt.IntValue(v.Integer), nil
	}
	return rt.NilValue, ErrAPI
}

// failure скрывает текст Lua/документа, сохраняя тип ресурсного отказа.
func failure(err error, line ...int) error {
	var quota rt.ContextTerminationError
	if errors.As(err, &quota) {
		return ErrResource
	}
	position := 0
	if len(line) > 0 {
		position = line[0]
	}
	var syntax *rt.SyntaxError
	if errors.As(err, &syntax) && syntax.Err.Got != nil {
		position = syntax.Err.Got.Line - strings.Count(prelude, "\n")
	}
	if position < 0 {
		position = 0
	}
	return &ScriptError{Line: position}
}

// Run исполняет source как Lua chunk в новой VM с editor API. ctx управляет
// отменой, host заимствуется до возврата; возвращает ctx/Host ошибку либо
// безопасный ErrScript/ErrResource. Успех разрешает host опубликовать draft.
// Никакие файлы, stdout, сеть и shell из Lua недоступны.
func Run(ctx context.Context, source []byte, host Host) (err error) {
	defer func() {
		var quota rt.ContextTerminationError
		if errors.As(err, &quota) {
			err = ErrResource
		}
		if ctx != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if !rt.QuotasAvailable {
		return ErrResource
	}
	if len(source) > MaxSourceBytes {
		return ErrAPI
	}
	source = bytes.TrimPrefix(source, []byte{0xef, 0xbb, 0xbf})
	if !utf8.Valid(source) {
		return &ScriptError{Line: 1}
	}
	if ctx == nil || host == nil || len(source) > MaxSourceBytes {
		return ErrAPI
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	r := newRuntime()
	defer r.Close(&err)
	request := r.SetEnvGoFunc(r.GlobalEnv(), "_editor_request", func(t *rt.Thread, c *rt.GoCont) (rt.Cont, error) {
		values, e := t.Yield(c.Etc())
		if e != nil {
			return nil, e
		}
		return c.PushingNext(t.Runtime, values...), nil
	}, 0, true)
	rt.SolemnlyDeclareCompliance(rt.ComplyCpuSafe|rt.ComplyMemSafe|rt.ComplyTimeSafe|rt.ComplyIoSafe, request)
	chunk, compileErr := r.CompileAndLoadLuaChunk("script.lua", append([]byte(prelude), source...), rt.TableValue(r.GlobalEnv()))
	if compileErr != nil {
		return failure(compileErr)
	}
	co := rt.NewThread(r)
	lastLine := 0
	hook := rt.NewGoFunction(func(t *rt.Thread, c *rt.GoCont) (rt.Cont, error) {
		if n, ok := c.Arg(1).TryInt(); ok {
			lastLine = int(n) - strings.Count(prelude, "\n")
		}
		return c.Next(), nil
	}, "line", 2, false)
	rt.SolemnlyDeclareCompliance(rt.ComplyCpuSafe|rt.ComplyMemSafe|rt.ComplyTimeSafe|rt.ComplyIoSafe, hook)
	co.SetupHooks(rt.DebugHooks{DebugHookFlags: rt.HookFlagLine, Hook: rt.FunctionValue(hook)})
	co.Start(chunk)
	defer func() {
		// Close отправляет остановку producer VM и ждёт её завершения, в том числе
		// при ошибке host после yield. Пользователь не может создавать другие threads.
		r.ResetTimeSlice()
		_, closeErr := co.Close(r.MainThread())
		if err == nil && closeErr != nil {
			err = failure(closeErr)
		}
	}()
	var resume []rt.Value
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		var yielded []rt.Value
		r.ResetTimeSlice()
		// Память ответа host учитывается в том же контексте, что все Lua frames.
		for _, value := range resume {
			if text, ok := value.TryString(); ok {
				r.RequireBytes(len(text))
			}
		}
		yielded, err = co.Resume(r.MainThread(), resume)

		if e := ctx.Err(); e != nil {
			return e
		}
		if err != nil {
			return failure(err, lastLine)
		}
		if co.Status() == rt.ThreadDead {
			return nil
		}
		if len(yielded) < 1 || len(yielded) > 5 {
			return ErrAPI
		}
		name, ok := yielded[0].TryString()
		if !ok || len(name) > 64 {
			return ErrAPI
		}
		req := Request{Name: name}
		for _, v := range yielded[1:] {
			a, e := scalar(v)
			if e != nil {
				return e
			}
			req.Args = append(req.Args, a)
		}
		values, e := host.Call(ctx, req)
		if e != nil {
			return e
		}
		if len(values) > 4 {
			return ErrAPI
		}
		resume = resume[:0]
		for _, v := range values {
			a, e := luaValue(v)
			if e != nil {
				return e
			}
			resume = append(resume, a)
		}
	}
}

// prelude оставляет только функции capability API, скрывая транспортный global.
const prelude = `local request = _editor_request
_editor_request = nil
editor = {}
--- Читает следующую порцию выбранного диапазона; nil означает EOF.
---@return string|nil
function editor.read() return request("read") end
--- Добавляет bytes в неопубликованную замену диапазона; пустая строка удаляет его.
---@param bytes string Порция не более 64 КиБ, EOL сохраняются.
---@return nil
function editor.write(bytes) return request("write", bytes) end
--- Планирует одну структурную операцию после успеха скрипта; с read/write не смешивается.
---@param format string json, jsonl или xml.
---@param operation string validate, format, keys, values, text, attributes, fold, tree или xpath.
---@return nil
function editor.structured(format, operation) return request("structured", format, operation) end
--- Планирует потоковый Base64 после успеха скрипта; без полного RAM буфера.
---@param decode boolean true декодирует, false кодирует.
---@param url boolean true выбирает URL-safe алфавит.
---@return nil
function editor.base64(decode, url) return request("base64", decode, url) end
`
