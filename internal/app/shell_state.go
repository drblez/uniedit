package app

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// captureShell снимает панели, активную вкладку и порядок видимых документов
// до удаления native views. Порция ABI ограничена 256 ID, текст файлов не читается.
func (o *desktopOwner) captureShell(ctx context.Context) ([]*desktopRecord, error) {
	if o.state == nil {
		return nil, nil
	}
	var ordered []*desktopRecord
	seen := make(map[document.DocumentID]bool)
	for offset := uint64(0); ; {
		ack, err := o.client.Call(ctx, qt.Request{Kind: qt.ProfileCommand, Arg0: 2, Arg1: offset}, nil)
		if err != nil {
			if ack.Payload != 0 {
				err = errors.Join(err, qt.FreePayload(ack.Payload))
			}
			return nil, err
		}
		if ack.Payload == 0 {
			return nil, ErrInvalid
		}
		data, readErr := qt.ReadPayload(ack.Payload, 0, 64<<10)
		err = errors.Join(readErr, qt.FreePayload(ack.Payload))
		if err != nil {
			return nil, err
		}
		var snapshot struct {
			Panels  session.ProfilePanels     `json:"panels"`
			Tabs    []string                  `json:"tabs"`
			Dialogs map[string]map[string]any `json:"dialogs"`
			Zooms   map[string]int32          `json:"zooms"`
		}
		if json.Unmarshal(data, &snapshot) != nil || len(snapshot.Tabs) > 256 || ack.Arg1 < offset || uint64(len(snapshot.Tabs)) > ack.Arg1-offset {
			return nil, ErrInvalid
		}
		if offset == 0 {
			o.active = document.DocumentID(ack.Arg0)
			p := o.profile
			p.Schema, p.Panels, p.Dialogs = 2, snapshot.Panels, snapshot.Dialogs
			if err = o.saveAppliedProfile(ctx, p); err != nil {
				return nil, err
			}
		}
		for _, text := range snapshot.Tabs {
			id, err := strconv.ParseUint(text, 10, 64)
			if err != nil || id == 0 || seen[document.DocumentID(id)] {
				return nil, ErrInvalid
			}
			r := o.records[document.DocumentID(id)]
			if r == nil {
				return nil, ErrInvalid
			}
			seen[document.DocumentID(id)] = true
			zoom := snapshot.Zooms[text]
			if zoom < -100 || zoom > 100 {
				return nil, ErrInvalid
			}
			r.zoom = zoom
			ordered = append(ordered, r)
		}
		offset += uint64(len(snapshot.Tabs))
		if offset == ack.Arg1 {
			break
		}
		if len(snapshot.Tabs) == 0 {
			return nil, ErrInvalid
		}
	}
	if len(ordered) != len(o.records) {
		return nil, ErrInvalid
	}
	return ordered, nil
}

// restoreTabOrder возвращает порядок registry после приоритетного восстановления
// новых записей; alias старых дубликатов не создаёт вторую видимую вкладку.
func (o *desktopOwner) restoreTabOrder(ctx context.Context, positions map[document.DocumentID]uint64) error {
	ids := make([]document.DocumentID, 0, len(positions))
	for id := range positions {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return positions[ids[i]] < positions[ids[j]] })
	for offset := 0; offset < len(ids); {
		end := min(offset+256, len(ids))
		page := make([]string, 0, end-offset)
		for _, id := range ids[offset:end] {
			page = append(page, strconv.FormatUint(uint64(id), 10))
		}
		data, err := json.Marshal(page)
		if err != nil {
			return err
		}
		if _, err = o.client.Call(ctx, qt.Request{Kind: qt.ProfileCommand, Arg0: 3, Arg1: uint64(offset)}, data); err != nil {
			return err
		}
		offset = end
	}
	return nil
}
