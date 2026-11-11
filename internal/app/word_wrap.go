package app

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// toggleWrap меняет только UI-настройку вкладки; крупный root проецируется
// ограниченным окном до включения native layout, чтобы GUI не раскладывал весь файл.
func (o *desktopOwner) toggleWrap(ctx context.Context, r *desktopRecord) error {
	id := r.source.Document.Snapshot().ID
	enabled := !o.wrapped[id]
	edit := r.editor != nil && !r.pendingProjection
	// Фильтр уже имеет bounded проекцию. Обычный project показал бы полный root
	// вместо видимых строк, поэтому при фильтре меняется только native layout.
	project := edit && r.filter == nil
	if edit {
		if err := o.capture(ctx, r, nil); err != nil {
			return err
		}
	}
	if enabled {
		if o.wrapped == nil {
			o.wrapped = make(map[document.DocumentID]bool)
		}
		o.wrapped[id] = true
		if project {
			if err := o.project(ctx, r); err != nil {
				delete(o.wrapped, id)
				return err
			}
		}
	}
	request := o.request(r, qt.WrapCommand)
	if enabled {
		request.Arg0 = 1
	}
	if _, err := o.client.Call(ctx, request, nil); err != nil {
		if enabled {
			delete(o.wrapped, id)
		}
		return err
	}
	if !enabled {
		delete(o.wrapped, id)
		if project {
			if err := o.project(ctx, r); err != nil {
				return errors.Join(err, o.tabState(ctx, r))
			}
		}
	}
	if !edit {
		return o.tabMetadata(ctx, r)
	}
	return o.tabState(ctx, r)
}
