package app

import (
	"context"
	"errors"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// checkpointBrowse сохраняет только metadata SourceRoot: размер лога не влияет
// на размер checkpoint, автономная редактируемая копия не создаётся.
func (o *desktopOwner) checkpointBrowse(ctx context.Context, r *desktopRecord, closed bool) error {
	if r.source == nil || r.source.View == nil || r.source.Source.ID == 0 {
		return ErrInvalid
	}
	if r.browseSession == 0 {
		if o.namespace == math.MaxUint64 {
			return document.ErrOverflow
		}
		o.namespace++
		r.browseSession = o.namespace
	}
	if r.browseCheckpoint == math.MaxUint64 {
		return document.ErrOverflow
	}
	next := r.browseCheckpoint + 1
	backend, err := o.state.CreateObject(ctx, platform.ObjectName{Kind: platform.SessionObject, ID: next, Generation: r.browseSession})
	if err != nil {
		return err
	}
	doc := r.source.Document.Snapshot()
	state := session.SessionDocument{Document: doc, Source: r.source.Source.Version, View: r.source.View.Snapshot(), SavedFormat: doc.Format, SourceRoot: true}
	options := recordPreferences(r)
	options.WordWrap = o.wrapped[doc.ID]
	if err = writeEditorManifest(ctx, backend, state, r.source.Source.Path, r.source.ReadOnlyRequested, options); err != nil {
		return err
	}
	if err = o.state.Sync(ctx); err != nil {
		return err
	}
	if err = o.registry.Append(ctx, session.RegistryEntry{DocumentID: doc.ID, Generation: r.browseSession, Checkpoint: next, Closed: closed, Active: o.active == doc.ID}); err != nil {
		return err
	}
	r.browseCheckpoint = next
	return nil
}

// restoreBrowse перечитывает ограниченный экран текущего файла, затем переносит
// позиции и режимы. Старую запись закрывает после durable checkpoint замены.
func (o *desktopOwner) restoreBrowse(ctx context.Context, entry session.RegistryEntry, cp *desktopSessionReader) (failure error) {
	saved := cp.state
	if saved.Document.ID != entry.DocumentID {
		return session.ErrManifestCorrupt
	}
	opened, err := o.open(ctx, desktopJob{path: cp.path.String(), browseOnly: true, format: &saved.Document.Format,
		wrapOnOpen: cp.preferences.WordWrap, readOnlyOnOpen: cp.preferences.ReadOnly})
	if err != nil {
		return err
	}
	if opened.Kind != "BrowseOpened" && opened.Kind != "Activated" {
		return ErrInvalid
	}
	o.restoreDocument = opened.DocumentID
	r := o.records[opened.DocumentID]
	if r == nil {
		return ErrInvalid
	}
	if opened.Kind == "Activated" {
		entry.Closed, entry.Active = true, false
		return o.registry.Append(ctx, entry)
	}
	input, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
	if input != nil {
		defer func() { failure = errors.Join(failure, o.closeSource(ctx, input)) }()
	}
	if err != nil {
		return err
	}
	nav := r.fileNavigator(input)
	v := saved.View
	current := r.source.View.Snapshot()
	v.ID, v.DocumentID, v.RootID, v.Revision = current.ID, current.DocumentID, current.RootID, current.Revision
	preamble, err := source.Preamble(r.source.Document.Snapshot().Format)
	if err != nil {
		return err
	}
	limit := r.source.Source.Version.Size - min(r.source.Source.Version.Size, uint64(len(preamble)))
	if r.source.ReadableBytes.Known {
		limit = min(limit, r.source.ReadableBytes.Value)
	}
	align := func(p document.DocPosition) (document.DocPosition, error) {
		return nav.Align(ctx, min(p.Offset, limit), false)
	}
	if v.Cursor, err = align(v.Cursor); err != nil {
		return err
	}
	if v.Viewport, err = align(v.Viewport); err != nil {
		return err
	}
	if v.Selection.Active {
		if v.Selection.Range.Start, err = align(v.Selection.Range.Start); err != nil {
			return err
		}
		if v.Selection.Range.End, err = align(v.Selection.Range.End); err != nil {
			return err
		}
		if v.Selection.Range.Start == v.Selection.Range.End {
			v.Selection.Active = false
			v.Selection.Range = document.DocRange{}
		}
	}
	// Производные фильтры старой исходной версии не назначаются новым байтам.
	v.FilterID = 0
	if err = r.source.View.Apply(current.Revision, v); err != nil {
		return err
	}
	r.xOffset = cp.ui.XOffset
	if err = o.browsePage(ctx, r, input, desktopJob{view: r.handle, action: qt.SeekAction, position: &v.Viewport}); err != nil {
		return err
	}
	if err = o.applyViewPreferences(ctx, r, cp.ui); err != nil {
		return err
	}
	if entry.Active {
		o.active = opened.DocumentID
	}
	if err = o.checkpointRecord(ctx, r, false); err != nil {
		return err
	}
	entry.Closed, entry.Active = true, false
	return o.registry.Append(ctx, entry)
}
