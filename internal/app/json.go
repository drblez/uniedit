package app

import (
	"context"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/structured"
)

// preparedWriter передаёт bounded UTF-8 chunks в неопубликованный add store.
type preparedWriter struct {
	ctx  context.Context
	edit *PreparedEdit
}

// Write сохраняет bytes draft без EOL нормализации исходных лексем.
func (w preparedWriter) Write(data []byte) (int, error) {
	written := 0
	for len(data) > 0 {
		count := min(len(data), 64<<10)
		if err := w.edit.appendExact(w.ctx, data[:count]); err != nil {
			return written, err
		}
		written += count
		data = data[count:]
	}
	return written, nil
}

// ValidateJSON проверяет полный root expected revision согласно opts, включая
// ReadOnly. ctx отменяет I/O/parser; ошибки не меняют root/view/history. События
// opts.Visit имеют исходные UTF-8 offsets и остаются draft до успешного возврата.
func (e *Editor) ValidateJSON(ctx context.Context, expected document.Revision, opts structured.JSONOptions) error {
	if e == nil || e.Document.Snapshot().Revision != expected {
		return document.ErrStale
	}
	input, err := source.NewRootUTF8Reader(ctx, e.Root, e.Resolver())
	if err != nil {
		return err
	}
	if err = structured.ValidateJSON(ctx, input, opts); err != nil {
		return err
	}
	if e.Document.Snapshot().Revision != expected {
		return document.ErrStale
	}
	return ctx.Err()
}

// FormatJSON подготавливает полный результат root expected revision на диске и
// фиксирует одной group общей истории. ctx/opts управляют ресурсами/отменой;
// invalid/stale/ReadOnly/ошибка I/O откатывают draft, исходный файл не записывается.
func (e *Editor) FormatJSON(ctx context.Context, expected document.Revision, group uint64, opts structured.JSONOptions) (failure error) {
	if err := e.Writable(expected); err != nil {
		return err
	}
	input, err := source.NewRootUTF8Reader(ctx, e.Root, e.Resolver())
	if err != nil {
		return err
	}
	span, err := e.WholeRange(ctx)
	if err != nil {
		return err
	}
	prepared, err := e.BeginEdit(ctx, expected, span, group)
	if err != nil {
		return err
	}
	defer func() {
		if !prepared.finished {
			failure = errors.Join(failure, prepared.Abort())
		}
	}()
	if err = structured.FormatJSON(ctx, input, preparedWriter{ctx: ctx, edit: prepared}, opts); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return prepared.Commit(ctx)
}

// Проверка реализации потокового io.Writer: formatter не собирает whole-root bytes.
var _ io.Writer = preparedWriter{}
