package document

import "context"

// WalkRoots обходит current/base и все roots действующих undo/redo ветвей.
// Head фиксируется одной короткой секцией; caller удерживает generation pin.
// Дубликаты допустимы: disk collector проверяет ID/checksum без RAM set.
func (h *History) WalkRoots(ctx context.Context, visit func(PageRef) error) error {
	if h == nil || ctx == nil || visit == nil {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state := h.current()
	if err := visit(state.Base); err != nil {
		return err
	}
	if err := visit(state.Snapshot.Root); err != nil {
		return err
	}
	expected := state.Snapshot.Root
	for cursor := state.Cursor; cursor.ID != 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry, err := h.entry(ctx, cursor)
		if err != nil {
			return err
		}
		if entry.After != expected {
			return ErrCorruptPage
		}
		if err = visit(entry.Before); err != nil {
			return err
		}
		if err = visit(entry.After); err != nil {
			return err
		}
		expected = entry.Before
		cursor = entry.Parent
	}
	if expected != state.Base {
		return ErrCorruptPage
	}
	expected = state.Snapshot.Root
	previous := state.Cursor
	for redo := state.Redo; redo.ID != 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := h.store.readPage(ctx, redo, 5)
		if err != nil {
			return err
		}
		entryRef, next := getRef(page[16:56]), getRef(page[56:96])
		if entryRef.ID == 0 || entryRef.ID >= redo.ID || next.ID >= redo.ID {
			return ErrCorruptPage
		}
		entry, err := h.entry(ctx, entryRef)
		if err != nil {
			return err
		}
		if entry.Before != expected || entry.Parent != previous {
			return ErrCorruptPage
		}
		if err = visit(entry.Before); err != nil {
			return err
		}
		if err = visit(entry.After); err != nil {
			return err
		}
		expected = entry.After
		previous = entryRef
		redo = next
	}
	return nil
}
