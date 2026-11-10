package app

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// xmlAction связывает XML menu IDs с тем же дисковым job/history, что JSON.
func (o *desktopOwner) xmlAction(ctx context.Context, r *desktopRecord, action uint64) (DesktopEvent, error) {
	spec := structuredActionSpec{xml: true, format: action == qt.XMLFormatAction, fold: action == qt.XMLFoldAction}
	if action == qt.XMLTextAction {
		spec.queryMode = 7
	}
	if action == qt.XMLAttributesAction {
		spec.queryMode = 8
	}
	return o.structuredAction(ctx, r, spec)
}
