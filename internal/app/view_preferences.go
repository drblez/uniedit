package app

import (
	"context"
	"encoding/binary"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// viewPreferencesField — совместимое расширение manifest для визуальных настроек.
// Старые manifests без поля читаются с нулевыми значениями; неизвестные поля сохраняются.
const viewPreferencesField uint32 = 101

// desktopViewPreferences не содержит текста или путей: только режимы и координаты.
type desktopViewPreferences struct {
	// XOffset — горизонтальные pixels; Zoom — значение SCI_GETZOOM.
	XOffset uint64
	Zoom    int32
	// Columns включает шкалу, Follow — слежение, AutoScroll — переход к концу.
	Columns, Follow, AutoScroll bool
	// WordWrap передаётся в стандартное SessionPreferencesField, без дублирования бита.
	WordWrap bool
	// Language — устойчивый идентификатор выбора подсветки.
	Language uint8
}

// recordPreferences снимает режимы до stopFollow и удаления native-проекций.
func recordPreferences(r *desktopRecord) desktopViewPreferences {
	return desktopViewPreferences{XOffset: r.xOffset, Zoom: r.zoom, Columns: r.columns,
		Follow: r.follow != nil && r.follow.Snapshot().Enabled, AutoScroll: r.autoScroll, Language: r.language}
}

// encode сериализует фиксированную схему 2; резерв всегда нулевой.
func (p desktopViewPreferences) encode() ([24]byte, error) {
	var data [24]byte
	if p.XOffset > math.MaxInt32 || p.Zoom < -100 || p.Zoom > 100 {
		return data, document.ErrInvalid
	}
	if _, err := highlight.LanguageFromID(p.Language); err != nil {
		return data, err
	}
	binary.LittleEndian.PutUint32(data[:4], 2)
	data[20] = p.Language
	for i, v := range []bool{p.Columns, p.Follow, p.AutoScroll} {
		if v {
			data[4] |= 1 << i
		}
	}
	binary.LittleEndian.PutUint64(data[8:16], p.XOffset)
	binary.LittleEndian.PutUint32(data[16:20], uint32(p.Zoom))
	return data, nil
}

// decodeViewPreferences отвергает неизвестную схему/биты/резерв, сохраняя исходный manifest.
func decodeViewPreferences(data []byte) (desktopViewPreferences, error) {
	if len(data) != 24 || (binary.LittleEndian.Uint32(data[:4]) != 1 && binary.LittleEndian.Uint32(data[:4]) != 2) || data[4]&^byte(7) != 0 || data[5] != 0 || data[6] != 0 || data[7] != 0 || (binary.LittleEndian.Uint32(data[:4]) == 1 && data[20] != 0) || data[21] != 0 || data[22] != 0 || data[23] != 0 {
		return desktopViewPreferences{}, session.ErrManifestCorrupt
	}
	p := desktopViewPreferences{XOffset: binary.LittleEndian.Uint64(data[8:16]), Zoom: int32(binary.LittleEndian.Uint32(data[16:20])), Columns: data[4]&1 != 0, Follow: data[4]&2 != 0, AutoScroll: data[4]&4 != 0, Language: data[20]}
	if _, err := p.encode(); err != nil {
		return p, err
	}
	return p, nil
}

// applyViewPreferences восстанавливает визуальные переключатели готовой вкладки.
// Follow включается только для SourceRoot; правки файла этот метод не выполняет.
func (o *desktopOwner) applyViewPreferences(ctx context.Context, r *desktopRecord, p desktopViewPreferences) error {
	if r.language != p.Language {
		r.language = p.Language
		o.tryStyling(ctx, r, true)
		if err := o.tabMetadata(ctx, r); err != nil {
			return err
		}
	}
	r.xOffset, r.zoom = p.XOffset, p.Zoom
	request := o.request(r, qt.ZoomCommand)
	request.Arg0 = uint64(int64(p.Zoom) + 100)
	if _, err := o.client.Call(ctx, request, nil); err != nil {
		return err
	}
	if p.Columns {
		if err := o.commandColumns(ctx, r, command.ColumnsOn); err != nil {
			return err
		}
	}
	if r.editor == nil {
		if p.Follow {
			if _, err := o.browseAction(ctx, r, desktopJob{action: qt.FollowAction, arg: 1}); err != nil {
				return err
			}
		}
		if p.AutoScroll {
			_, err := o.browseAction(ctx, r, desktopJob{action: qt.AutoScrollAction, arg: 1})
			return err
		}
		r.autoScroll = false
		if err := o.browseMetadata(ctx, r); err != nil {
			return err
		}
		return o.restoreBrowseSelection(ctx, r)
	}
	// После swap и восстановления шкалы доступная высота может отличаться от
	// скрытого draft. Финальный scroll применяется уже к настоящей геометрии.
	return o.restoreSelection(ctx, r)
}
