//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/structured"
	"git.drblez.ru/drblez/uniedit/internal/worker"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// privacySink хранит только синтетическую сериализованную production диагностику.
type privacySink struct{ bytes.Buffer }

// WriteEvent принимает только сериализованное production событие без file I/O.
func (s *privacySink) WriteEvent(_ context.Context, p []byte) error {
	_, err := s.Buffer.Write(p)
	return err
}

// TestPrivacyDiagnosticsAndXXE проверяет реальный XPath worker, private permissions,
// запрет external entity доступа и отсутствие secret/query/path в diagnostic JSON.
func TestPrivacyDiagnosticsAndXXE(t *testing.T) {
	const secret = "SYNTHETIC_PRIVATE_SENTINEL_729A"
	journal, err := diagnostics.New(4)
	if err != nil {
		t.Fatal(err)
	}
	fault := app.Guard(7, app.Format, func() error { panic(secret + " /synthetic/private-file") })
	code, trace := diagnostics.FromError(errors.Join(errors.New(secret+" synthetic query"), fault))
	if err = journal.Record(diagnostics.Event{OperationID: 7, Kind: "Format", Outcome: "Failed", Code: code, Trace: trace}); err != nil {
		t.Fatal(err)
	}
	sink := &privacySink{}
	if err = journal.Flush(t.Context(), sink); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{secret, "synthetic query", "private-file"} {
		if bytes.Contains(sink.Bytes(), []byte(token)) {
			t.Fatal("private cause escaped diagnostic schema")
		}
	}
	f := newRemoteMatchFixture(t)
	sentinel := filepath.Join(f.state, "external-sentinel.txt")
	if err = os.WriteFile(sentinel, []byte(secret), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := d.OpenObject(f.ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 3, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	input := fmt.Sprintf(`<!DOCTYPE r SYSTEM "file://%s"><r>&outside;</r>`, filepath.ToSlash(sentinel))
	writeRemoteMatchText(t, f.ctx, f.line, input)
	query, _ := json.Marshal(structured.XPathRequest{Expression: "//*"})
	writeRemoteMatchText(t, f.ctx, f.pattern, string(query))
	if _, err = worker.RunRemoteXPath(f.ctx, f.line, f.pattern, output, 8<<20, time.Second, nil); err == nil {
		t.Fatal("DTD/XXE accepted")
	}
	size, err := output.Size(f.ctx)
	if err != nil || size != 0 {
		t.Fatal("XXE output published", size, err)
	}
	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != secret {
		t.Fatal("external file changed", err)
	}
	if runtime.GOOS != "windows" {
		entries, err := os.ReadDir(f.state)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm()&0077 != 0 {
				t.Fatal("private file accessible to other users", entry.Name(), info.Mode())
			}
		}
	}
}
