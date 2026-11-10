package app

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// jsonAction связывает JSON menu IDs с общим typed whole-root dispatcher.
func (o *desktopOwner) jsonAction(ctx context.Context, r *desktopRecord, action uint64) (DesktopEvent, error) {
	if action == qt.UnfoldAllAction {
		return DesktopEvent{Kind: "JSONChecked", DocumentID: r.source.Document.Snapshot().ID}, o.filterRequestAction(ctx, r, qt.ResetFilterAction, nil)
	}
	spec := structuredActionSpec{lines: action == qt.JSONLValidateAction || action == qt.JSONLFormatAction, format: action == qt.JSONFormatAction || action == qt.JSONLFormatAction, fold: action == qt.FoldBlockAction}
	if action == qt.JSONKeysAction {
		spec.queryMode = 5
	}
	if action == qt.JSONValuesAction {
		spec.queryMode = 6
	}
	return o.structuredAction(ctx, r, spec)
}
