//go:build integration && linux

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/result"
)

// exportNamedIO дополняет файловую fault-пробу immutable именем тестового ledger.
type exportNamedIO struct {
	*exportTestIO
	name string
}

// SourceName возвращает только имя исходника 3, закреплённого fixture; не читает
// актуальные пользовательские файлы и сохраняет одинаковый результат при resume.
func (b exportNamedIO) SourceName(ctx context.Context, id uint64) (string, error) {
	if id != 3 {
		return "", result.ErrCorrupt
	}
	return b.name, ctx.Err()
}

// TestExportFileNamesResumeInsideLongPrefix проверяет escaped имя, UTF-8 границы,
// checkpoint посреди длинного prefix и byte-identical полный/выбранный вывод.
func TestExportFileNamesResumeInsideLongPrefix(t *testing.T) {
	for _, selected := range []bool{false, true} {
		t.Run(map[bool]string{false: "all", true: "selected"}[selected], func(t *testing.T) {
			store, files, plan, expected := exportFixture(t, selected)
			plan.Format = "file-text-v1"
			plan.SourceLedger = result.LedgerBoundary{Bytes: 1024, IndexBytes: 64 + 3*32, Sources: 3}
			label := "C:\\" + strings.Repeat("\u2028", 19000) + "\n\t\".log"
			output := exportNamedIO{files, label}
			quoted, err := json.Marshal(label)
			if err != nil {
				t.Fatal(err)
			}
			expected = bytes.ReplaceAll(expected, []byte("\n3:"), append(append([]byte("\n"), quoted...), ':'))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			writes := 0
			files.onWrite = func() {
				writes++
				if writes == 3 {
					cancel()
				}
			}
			engine, err := result.StartExport(t.Context(), store, output, plan, func() time.Time { files.clock = files.clock.Add(2 * time.Second); return files.clock })
			if err != nil {
				t.Fatal(err)
			}
			if err = engine.Run(ctx, nil); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			point := engine.Checkpoint()
			if point.Cursor.Phase != "Prefix" || point.Cursor.Offset == 0 {
				t.Fatal("not inside prefix", point.Cursor)
			}
			files.resetOwner(t)
			engine, err = result.ResumeExport(t.Context(), store, output, plan, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err = engine.Run(t.Context(), nil); err != nil {
				t.Fatal(err)
			}
			actual, err := os.ReadFile(files.dest)
			if err != nil || !bytes.Equal(actual, expected) {
				t.Fatal("different export", len(actual), len(expected), err)
			}
		})
	}
}
