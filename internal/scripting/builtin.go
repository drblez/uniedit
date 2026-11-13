package scripting

import (
	"context"
	"embed"
	"errors"
	"github.com/arnodel/golua/code"
	"io"
	"strconv"
	"sync"

	rt "github.com/arnodel/golua/runtime"
)

// ErrBase64 означает неверный алфавит/padding; весь неопубликованный результат отбрасывается.
var ErrBase64 = errors.New("неверные данные Base64")

// builtins содержит неизменяемые поставляемые команды без установки внешних Lua-файлов.
//
//go:embed builtin/*.lua
var builtins embed.FS

// Builtin возвращает принадлежащий caller Lua-исходник действия action, либо
// nil,false для действия ядра. ID сохраняют ABI/профили; данные пользователя не входят.
func Builtin(action uint64) ([]byte, bool) {
	name := ""
	switch {
	case action >= 37 && action <= 43 || action == 52:
		name = "json"
	case action >= 45 && action <= 49 || action == 53 || action == 55:
		name = "xml"
	case action >= 59 && action <= 62:
		name = "base64_commands"
	}
	if name == "" {
		return nil, false
	}
	data, err := builtins.ReadFile("builtin/" + name + ".lua")
	if err != nil {
		return nil, false
	}
	return append([]byte("local action = "+strconv.FormatUint(action, 10)+"\n"), data...), true
}

// base64Unit кэширует только неизменяемый bytecode встроенного алгоритма;
// runtime, globals и данные документа между порциями не разделяются.
var base64Unit = sync.OnceValues(func() (*code.Unit, error) {
	program, err := builtins.ReadFile("builtin/base64.lua")
	if err != nil {
		return nil, ErrScript
	}
	// Здесь компилируется фиксированный поставляемый исходник, не пользовательские данные.
	r := rt.New(io.Discard)
	defer r.Close(nil)
	unit, _, err := r.CompileLuaChunk("base64.lua", program)
	return unit, err
})

// TransformBase64 потоково выполняет decode/url над input, пишет draft в output.
// ctx отменяет чтение/запись и VM; input/output заимствуются до возврата. Ошибка
// требует отбросить весь output. Размер файла не ограничен памятью одной VM:
// новая VM на порцию исключает накопительный allocation counter upstream.
func TransformBase64(ctx context.Context, input io.Reader, output io.Writer, decode, url bool) error {
	if !rt.QuotasAvailable {
		return ErrResource
	}
	if ctx == nil || input == nil || output == nil {
		return ErrAPI
	}
	program, err := base64Unit()
	if err != nil {
		return ErrScript
	}
	carry := ""
	ended := false
	// 3 КиБ превращаются максимум в 4 КиБ Base64; короткий участок важен и под race.
	buffer := make([]byte, 3<<10)
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		n, readErr := input.Read(buffer)
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		if n == 0 && readErr == nil {
			return io.ErrNoProgress
		}
		out, tail, done, err := base64Block(ctx, program, string(buffer[:n]), carry, readErr == io.EOF, decode, url, ended)
		if err != nil {
			return err
		}
		if out != "" {
			written, e := output.Write([]byte(out))
			if e != nil {
				return e
			}
			if written != len(out) {
				return io.ErrShortWrite
			}
		}
		carry, ended = tail, done
		if readErr == io.EOF {
			return nil
		}
	}
}

// base64Block исполняет один ограниченный участок Lua; сохраняет только хвост.
func base64Block(ctx context.Context, program *code.Unit, data, carry string, final, decode, url, ended bool) (out, tail string, done bool, err error) {
	if err = ctx.Err(); err != nil {
		return
	}
	defer func() {
		var quota rt.ContextTerminationError
		if errors.As(err, &quota) {
			err = ErrResource
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	r := newRuntime()
	defer r.Close(&err)
	r.ResetTimeSlice()
	_, err = r.MainThread().CallContext(rt.RuntimeContextDef{HardLimits: rt.RuntimeResources{Millis: 1000}}, func() error {
		r.SetEnv(r.GlobalEnv(), "data", rt.StringValue(data))
		r.RequireBytes(len(data))
		r.SetEnv(r.GlobalEnv(), "carry", rt.StringValue(carry))
		for name, value := range map[string]bool{"final": final, "decode": decode, "url": url, "ended": ended} {
			r.SetEnv(r.GlobalEnv(), name, rt.BoolValue(value))
		}
		chunk := r.LoadLuaUnit(program, rt.TableValue(r.GlobalEnv()))
		result, e := rt.Call1(r.MainThread(), rt.FunctionValue(chunk))
		if e != nil {
			return e
		}
		table, ok := result.TryTable()
		if !ok {
			return ErrScript
		}
		out, ok = table.Get(rt.IntValue(1)).TryString()
		if !ok {
			return ErrScript
		}
		tail, ok = table.Get(rt.IntValue(2)).TryString()
		if !ok || len(tail) > 3 {
			return ErrScript
		}
		done, ok = table.Get(rt.IntValue(3)).TryBool()
		if !ok {
			return ErrScript
		}
		return nil
	})
	if e := ctx.Err(); e != nil {
		err = e
	} else if err != nil {
		if errors.Is(failure(err), ErrResource) {
			err = ErrResource
		} else {
			err = ErrBase64
		}
	}
	return
}
