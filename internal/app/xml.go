package app

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/structured"
)

// ValidateXML проверяет весь root expected revision, включая ReadOnly.
// ctx/opts управляют отменой/ресурсами; namespace/ошибки имеют исходные spans,
// внешние ресурсы не читаются, root/view/history не изменяются.
func (e *Editor) ValidateXML(ctx context.Context, expected document.Revision, opts structured.XMLOptions) error {
	if e == nil || e.Document.Snapshot().Revision != expected {
		return document.ErrStale
	}
	input, err := source.NewRootUTF8Reader(ctx, e.Root, e.Resolver())
	if err != nil {
		return err
	}
	opts.SourceEncoding = string(e.Root.Format().Encoding)
	if err = structured.ValidateXML(ctx, input, opts); err != nil {
		return err
	}
	if e.Document.Snapshot().Revision != expected {
		return document.ErrStale
	}
	return ctx.Err()
}

// FormatXML подготавливает консервативный результат полного root на диске и
// фиксирует одной group истории на expected revision. ctx/opts задают отмену и
// допуск; unsafe/malformed/stale/ReadOnly/I/O ошибки откатывают весь draft.
// Значимое содержимое не нормализуется и исходный файл автоматически не пишется.
func (e *Editor) FormatXML(ctx context.Context, expected document.Revision, group uint64, opts structured.XMLOptions) (failure error) {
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
	opts.SourceEncoding = string(e.Root.Format().Encoding)
	if err = structured.FormatXML(ctx, input, preparedWriter{ctx: ctx, edit: prepared}, opts); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return prepared.Commit(ctx)
}
