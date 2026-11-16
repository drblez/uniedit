package app

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
)

// selectLanguage обновляет подсветку и метаданные, сохраняя текст и историю.
func (o *desktopOwner) selectLanguage(ctx context.Context, r *desktopRecord, choice uint64) error {
	if choice > 255 {
		return highlight.ErrInvalid
	}
	if _, err := highlight.LanguageFromID(uint8(choice)); err != nil {
		return err
	}
	previous := r.language
	r.language = uint8(choice)
	if err := o.checkpointRecord(ctx, r, false); err != nil {
		r.language = previous
		return err
	}
	o.tryStyling(ctx, r, true)
	return o.tabMetadata(ctx, r)
}
