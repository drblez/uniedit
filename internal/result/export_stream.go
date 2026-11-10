package result

import "context"

// StreamExport выводит тот же UTF-8 формат, что файловый Export, порциями ≤64 КиБ.
// ctx ограничивает чтение/отмену; plan фиксирует boundary/выбор/полноту; selected
// разрешает ordinal выбранной строки (для All не нужен), name — имя источника
// file-text-v1. emit заимствует порцию до возврата. Возвращает первую ошибку,
// не публикует clipboard и не материализует весь результат в RAM.
func (s *Store) StreamExport(ctx context.Context, plan ExportPlan, selected func(context.Context, uint64) (uint64, error), name func(context.Context, uint64) (string, error), emit func([]byte) error) error {
	if ctx == nil || emit == nil || !plan.valid() || !plan.Selection.All && selected == nil || plan.Format == "file-text-v1" && name == nil {
		return ErrInvalid
	}
	if err := s.verifyExportBoundary(ctx, plan); err != nil {
		return err
	}
	e := &exportText{store: s, plan: plan, name: name, selected: func(ctx context.Context, _ ExportSelection, ordinal uint64) (uint64, error) {
		return selected(ctx, ordinal)
	}}
	cursor := ExportCursor{Phase: "Header"}
	for cursor.Phase != "Done" {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, next, err := e.nextPart(ctx, cursor)
		if err != nil {
			return err
		}
		if len(data) > 0 {
			if err = emit(data); err != nil {
				return err
			}
		}
		cursor = next
	}
	return nil
}
