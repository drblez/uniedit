package app

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/scripting"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// scriptFile читает только явно выбранный локальный Lua через controlled worker.
// Metadata до/после исключает смешивание двух версий; текст не попадает в журнал.
func (o *desktopOwner) scriptFile(ctx context.Context, path string) (data []byte, failure error) {
	path, err := source.NormalizePath(o.options.BasePath, path)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(filepath.Ext(path), ".lua") {
		return nil, scripting.ErrAPI
	}
	file, err := o.pool.OpenSource(ctx, worker.ViewportRole, path, []worker.ResourceKey{{Generation: 1}})
	if file != nil {
		defer func() { failure = errors.Join(failure, o.closeSource(ctx, file)) }()
	}
	if err != nil {
		return nil, err
	}
	before, err := file.SourceMetadata(ctx)
	if err != nil {
		return nil, err
	}
	if before.Size > uint64(scripting.MaxSourceBytes) {
		return nil, scripting.ErrResource
	}
	data = make([]byte, int(before.Size))
	for offset := 0; offset < len(data); {
		n, e := file.ReadAt(ctx, data[offset:min(len(data), offset+scripting.ChunkBytes)], int64(offset))
		offset += n
		if e != nil && e != io.EOF {
			return nil, e
		}
		if n == 0 {
			return nil, io.ErrUnexpectedEOF
		}
	}
	after, err := file.SourceMetadata(ctx)
	if err != nil {
		return nil, err
	}
	if after.Identity != before.Identity || after.Size != before.Size || after.Modified != before.Modified {
		return nil, source.ErrStaleSource
	}
	return data, nil
}

// scriptAction связывает Lua с тем же serialized actor и историей, что ввод.
func (o *desktopOwner) scriptAction(ctx context.Context, r *desktopRecord, action uint64) (event DesktopEvent, failure error) {
	event = DesktopEvent{Kind: "ScriptExecuted", DocumentID: r.source.Document.Snapshot().ID}
	lease, err := o.admitSearchQuery(ctx, scripting.AdmissionBytes)
	if err != nil {
		return event, err
	}
	defer lease.Release()
	program, builtin := scripting.Builtin(action)
	if !builtin {
		if action != qt.RunScriptAction {
			return event, scripting.ErrAPI
		}
		choice, path, err := o.prompt(ctx, r, 14, "")
		if err != nil {
			return event, err
		}
		if choice == 0 {
			event.Kind = "Cancelled"
			return event, nil
		}
		program, err = o.scriptFile(ctx, path)
		if err != nil {
			return event, err
		}
	}
	run := func() error {
		var s *scriptEdit
		if r.editor != nil && !r.pendingProjection {
			if err := o.capture(ctx, r, nil); err != nil {
				return err
			}
			group, err := r.editor.History.NextGroupID(ctx)
			if err != nil {
				return err
			}
			s, err = newScriptEdit(ctx, r.editor, r.editor.Document.Snapshot().Revision, group)
			if err != nil {
				return err
			}
			s.beforeWrite = func(ctx context.Context, span document.DocRange) error { return o.validateFilterEdit(ctx, r, span) }
		} else {
			s = &scriptEdit{group: o.operation}
			stream, selected, err := o.selectionStream(r)
			if err != nil {
				return err
			}
			if selected {
				s.stream = stream
			} else {
				s.stream = func(ctx context.Context, emit func([]byte) error) error {
					return o.withStructuredInput(ctx, r, func(input io.Reader) error { _, err := io.Copy(writerFunc(emit), input); return err })
				}
			}
		}
		err := s.execute(ctx, program, func(request scripting.Request) error {
			var e error
			event, e = o.scriptStructure(ctx, r, request)
			return e
		})
		if err != nil {
			return err
		}
		if s.prepared != nil {
			if err = o.project(ctx, r); err != nil {
				return err
			}
			return o.tabState(ctx, r)
		}
		return nil
	}
	if r.editor != nil {
		failure = o.withCommandInput(ctx, r, run)
	} else {
		failure = run()
	}
	return event, failure
}

// writerFunc преобразует borrowing callback в синхронный writer для Browse.
type writerFunc func([]byte) error

// Write передаёт data callback; возвращает полный размер либо его ошибку.
func (f writerFunc) Write(data []byte) (int, error) {
	if err := f(data); err != nil {
		return 0, err
	}
	return len(data), nil
}

// scriptStructure принимает только проверенные primitive operations API ядра;
// выбор команд/ролей находится в .lua, а файловые контракты остаются общими.
func (o *desktopOwner) scriptStructure(ctx context.Context, r *desktopRecord, request scripting.Request) (DesktopEvent, error) {
	format, operation := request.Args[0].Bytes, request.Args[1].Bytes
	invalid := func() (DesktopEvent, error) { return DesktopEvent{}, scripting.ErrAPI }
	if format != "json" && format != "jsonl" && format != "xml" {
		return invalid()
	}
	if operation == "tree" || operation == "xpath" {
		if format == "jsonl" || operation == "xpath" && format != "xml" {
			return invalid()
		}
		action := uint64(qt.JSONTreeAction)
		if format == "xml" {
			action = qt.XMLTreeAction
		}
		if operation == "xpath" {
			action = qt.XPathAction
		}
		return o.structureAction(ctx, r, action)
	}
	spec := structuredActionSpec{xml: format == "xml", lines: format == "jsonl"}
	switch operation {
	case "validate":
	case "format":
		spec.format = true
	case "fold":
		if spec.lines {
			return invalid()
		}
		spec.fold = true
	case "keys":
		if format != "json" {
			return invalid()
		}
		spec.queryMode = 5
	case "values":
		if format != "json" {
			return invalid()
		}
		spec.queryMode = 6
	case "text":
		if !spec.xml {
			return invalid()
		}
		spec.queryMode = 7
	case "attributes":
		if !spec.xml {
			return invalid()
		}
		spec.queryMode = 8
	default:
		return invalid()
	}
	return o.structuredAction(ctx, r, spec)
}
