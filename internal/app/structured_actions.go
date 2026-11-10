package app

import (
	"context"
	"errors"
	"io"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/structured"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// structuredActionSpec описывает закрытое menu action без текста пользователя.
type structuredActionSpec struct {
	xml, lines, format, fold bool
	queryMode                uint64
}

// structuredHit содержит только координаты/флаги, не удерживает borrowed XML names.
type structuredHit struct {
	start, end       structured.Position
	container, match bool
}

// structuredAction выполняет общий whole-root job для JSON/XML поверх Go history.
func (o *desktopOwner) structuredAction(ctx context.Context, r *desktopRecord, spec structuredActionSpec) (event DesktopEvent, failure error) {
	family := "JSON"
	if spec.xml {
		family = "XML"
	}
	event = DesktopEvent{Kind: family + "Checked", DocumentID: r.source.Document.Snapshot().ID}
	if r.editor != nil {
		if err := o.capture(ctx, r, nil); err != nil {
			return event, err
		}
	}
	outer, err := o.admitSearchQuery(ctx, 2<<20)
	if err != nil {
		return event, err
	}
	defer outer.Release()
	memory := &structuredBudget{admit: o.structuredAdmission}
	defer func() { failure = errors.Join(failure, memory.close()) }()
	lastProgress := time.Time{}
	progress := func(position structured.Position) error {
		if time.Since(lastProgress) >= 250*time.Millisecond {
			select {
			case o.progress <- DesktopEvent{Kind: "StructuredProgress", DocumentID: event.DocumentID, Bytes: position.Offset}:
			default:
			}
			lastProgress = time.Now()
		}
		return ctx.Err()
	}
	from := uint64(0)
	if spec.fold || spec.queryMode != 0 {
		from, err = o.structuredCursor(ctx, r)
		if err != nil {
			return event, err
		}
	}
	var hit, first *structuredHit
	visit := func(e structuredHit) error {
		if spec.fold && e.container && e.start.Offset <= from && from < e.end.Offset && (hit == nil || e.start.Offset >= hit.start.Offset && e.end.Offset <= hit.end.Offset) {
			copy := e
			hit = &copy
		}
		if spec.queryMode != 0 && e.match {
			if first == nil {
				copy := e
				first = &copy
			}
			if hit == nil && e.start.Offset >= from {
				copy := e
				hit = &copy
			}
		}
		return nil
	}
	jsonOptions := structured.JSONOptions{Lines: spec.lines, Admit: memory.reserve, Progress: progress, Visit: func(e structured.JSONEvent) error {
		return visit(structuredHit{start: e.Start, end: e.End, container: e.Kind == "object" || e.Kind == "array", match: e.Match})
	}}
	xmlOptions := structured.XMLOptions{Admit: memory.reserve, SourceEncoding: string(r.source.Document.Snapshot().Format.Encoding), Progress: progress, Visit: func(e structured.XMLEvent) error {
		return visit(structuredHit{start: e.Start, end: e.End, container: e.Kind == "element", match: e.Match})
	}}
	if spec.queryMode != 0 {
		query, ok, err := o.promptSearchMode(ctx, r, spec.queryMode)
		if err != nil || !ok {
			return event, err
		}
		defer query.memory.Release()
		if query.Regexp || query.WholeWord || !query.CaseSensitive || query.Scope != 1 {
			return event, ErrInvalid
		}
		if spec.xml {
			xmlOptions.Query = &structured.XMLQuery{Pattern: query.Pattern, Text: spec.queryMode == 7, Attributes: spec.queryMode == 8}
		} else {
			jsonOptions.Query = &structured.JSONQuery{Pattern: query.Pattern, Keys: spec.queryMode == 5, Values: spec.queryMode == 6}
		}
	}
	run := func() error {
		if spec.format {
			if r.editor == nil || r.pendingProjection {
				return document.ErrReadOnly
			}
			event.Kind = family + "Formatted"
			group, err := r.editor.History.NextGroupID(ctx)
			if err != nil {
				return err
			}
			if spec.xml {
				err = r.editor.FormatXML(ctx, r.editor.Document.Snapshot().Revision, group, xmlOptions)
			} else {
				err = r.editor.FormatJSON(ctx, r.editor.Document.Snapshot().Revision, group, jsonOptions)
			}
			if err != nil {
				return err
			}
			if err = o.project(ctx, r); err != nil {
				return err
			}
			return o.tabState(ctx, r)
		}
		err := o.withStructuredInput(ctx, r, func(input io.Reader) error {
			if spec.xml {
				return structured.ValidateXML(ctx, input, xmlOptions)
			}
			return structured.ValidateJSON(ctx, input, jsonOptions)
		})
		if err != nil {
			return err
		}
		if hit == nil && spec.queryMode != 0 {
			hit = first
		}
		if spec.fold && hit != nil {
			if hit.end.Line <= hit.start.Line+1 {
				_, err := o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte("Внутри блока нет отдельных строк для сворачивания."))
				return err
			}
			event.Kind = family + "Folded"
			return o.filterRequestAction(ctx, r, qt.ExcludeAction, &filterDirect{predicate: view.LinePredicate{Pattern: "structural range", CaseSensitive: true}, excludeFirst: hit.start.Line + 1, excludeAfter: hit.end.Line})
		}
		if hit != nil {
			event.Kind = family + "Found"
			return o.revealStructuredRange(ctx, r, hit.start, hit.end)
		}
		text := family + ": синтаксис корректен."
		if spec.lines {
			text = "JSON Lines: все непустые исходные строки корректны."
		}
		if spec.queryMode != 0 {
			text = family + ": совпадений в выбранной роли нет."
		}
		_, err = o.client.Call(ctx, qt.Request{Kind: qt.NoticeCommand}, []byte(text))
		return err
	}
	if r.editor != nil {
		failure = o.withCommandInput(ctx, r, run)
	} else {
		failure = run()
	}
	var problem *structured.SyntaxError
	if ctx.Err() == nil && !errors.Is(failure, context.Canceled) && errors.As(failure, &problem) {
		event.StructuredLine = problem.Position.Line
		event.StructuredColumn = problem.Position.Column
		event.StructuredOffset = problem.Position.Offset
		failure = errors.Join(failure, o.revealStructuredRange(ctx, r, problem.Position, problem.Position))
	}
	return event, failure
}
