//go:build noquotas

package scripting

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// TestRejectsUnavailableQuotas запрещает обход sandbox через ошибочные build tags.
func TestRejectsUnavailableQuotas(t *testing.T) {
	if err := Run(t.Context(), []byte(`while true do end`), hostFunc(nil)); !errors.Is(err, ErrResource) {
		t.Fatal(err)
	}
	if err := TransformBase64(t.Context(), strings.NewReader("data"), new(bytes.Buffer), false, false); !errors.Is(err, ErrResource) {
		t.Fatal(err)
	}
}
