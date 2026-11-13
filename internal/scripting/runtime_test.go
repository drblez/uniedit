package scripting

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// hostFunc адаптирует изолированный callback тестового capability API.
type hostFunc func(context.Context, Request) ([]Value, error)

// Call передаёт только собственные синтетические данные теста.
func (f hostFunc) Call(ctx context.Context, r Request) ([]Value, error) { return f(ctx, r) }

// TestRunStreamingAndSandbox проверяет реальные yield/resume и отсутствие I/O libs.
func TestRunStreamingAndSandbox(t *testing.T) {
	var output strings.Builder
	reads := 0
	host := hostFunc(func(_ context.Context, r Request) ([]Value, error) {
		switch r.Name {
		case "read":
			reads++
			if reads == 1 {
				return []Value{String("а\x00\r\n")}, nil
			}
			return []Value{{}}, nil
		case "write":
			output.WriteString(r.Args[0].Bytes)
			return nil, nil
		}
		return nil, ErrAPI
	})
	source := `assert(io==nil and os==nil and package==nil and debug==nil and coroutine==nil)
assert(dofile==nil and loadfile==nil and load==nil and print==nil and warn==nil)
while true do local s=editor.read(); if s==nil then break end; editor.write(s) end`
	if err := Run(t.Context(), []byte(source), host); err != nil {
		t.Fatal(err)
	}
	if output.String() != "а\x00\r\n" || reads != 2 {
		t.Fatal(output.String(), reads)
	}
}

// TestRunErrorsAndQuotas проверяет ресурсные отказы и численную позицию без утечек.
func TestRunErrorsAndQuotas(t *testing.T) {
	for _, test := range []struct {
		name, source string
		want         error
	}{
		{"syntax", "local = private_secret", ErrScript},
		{"runtime", "local x=1\nerror('private_secret')", ErrScript},
		{"loop", "while true do end", ErrResource},
		{"memory", `local s=string.rep('x',64*1024*1024)`, ErrResource},
		{"deep", strings.Repeat("(", 500) + "x" + strings.Repeat(")", 500), ErrScript},
		{"large_api", `editor.write(string.rep('x',65537))`, ErrAPI},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := Run(t.Context(), []byte(test.source), hostFunc(func(context.Context, Request) ([]Value, error) { return nil, ErrAPI }))
			if !errors.Is(err, test.want) || strings.Contains(err.Error(), "private_secret") {
				t.Fatal(err)
			}
			if test.name == "runtime" {
				var e *ScriptError
				if !errors.As(err, &e) || e.Line != 2 {
					t.Fatal("line", err)
				}
			}
		})
	}
}

// TestRunCancellationAndHostError проверяет bounded Cancel и завершение coroutine.
func TestRunCancellationAndHostError(t *testing.T) {
	for range 20 {
		sentinel := errors.New("host failed")
		if err := Run(t.Context(), []byte(`editor.read()`), hostFunc(func(context.Context, Request) ([]Value, error) { return nil, sentinel })); !errors.Is(err, sentinel) {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	timer := time.AfterFunc(30*time.Millisecond, cancel)
	defer timer.Stop()
	if err := Run(ctx, []byte(`while true do end`), hostFunc(func(context.Context, Request) ([]Value, error) { return nil, nil })); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestBuiltinRouting проверяет именно Lua описание всех прежних structured ID.
func TestBuiltinRouting(t *testing.T) {
	expected := map[uint64]string{37: "json/validate", 38: "json/format", 39: "json/keys", 40: "json/values", 41: "jsonl/validate", 42: "jsonl/format", 43: "json/fold", 52: "json/tree", 45: "xml/validate", 46: "xml/format", 47: "xml/text", 48: "xml/attributes", 49: "xml/fold", 53: "xml/tree", 55: "xml/xpath"}
	for id, want := range expected {
		source, ok := Builtin(id)
		if !ok {
			t.Fatal(id)
		}
		called := false
		err := Run(t.Context(), source, hostFunc(func(_ context.Context, r Request) ([]Value, error) {
			called = true
			if r.Name != "structured" || r.Args[0].Bytes+"/"+r.Args[1].Bytes != want {
				t.Fatal(id, r)
			}
			return nil, nil
		}))
		if err != nil || !called {
			t.Fatal(id, err)
		}
	}
	if _, ok := Builtin(44); ok {
		t.Fatal("unfold is core UI")
	}
}

// TestRunGsub проверяет upstream исправление удаления целой строки.
func TestRunGsub(t *testing.T) {
	var output string
	err := Run(t.Context(), []byte(`local s=(" \t\r\n"):gsub("%s","");assert(s=="");editor.write(("  x"):gsub(" ",""))`), hostFunc(func(_ context.Context, r Request) ([]Value, error) { output = r.Args[0].Bytes; return nil, nil }))
	if err != nil || output != "x" {
		t.Fatal(output, err)
	}
}

// TestHostWaitDoesNotConsumeLuaSlice проверяет медленное host I/O между resume.
func TestHostWaitDoesNotConsumeLuaSlice(t *testing.T) {
	err := Run(t.Context(), []byte(`editor.read();editor.write("ok")`), hostFunc(func(_ context.Context, r Request) ([]Value, error) {
		if r.Name == "read" {
			timer := time.NewTimer(1100 * time.Millisecond)
			defer timer.Stop()
			<-timer.C
		}
		return nil, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
}

// TestHostStringsCannotBypassMemoryLimit проверяет общий memory counter всех resume.
func TestHostStringsCannotBypassMemoryLimit(t *testing.T) {
	err := Run(t.Context(), []byte(`local all={};while true do all[#all+1]=editor.read() end`), hostFunc(func(context.Context, Request) ([]Value, error) {
		return []Value{String(strings.Repeat("x", ChunkBytes))}, nil
	}))
	if !errors.Is(err, ErrResource) {
		t.Fatal(err)
	}
}
