package app

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/command"
)

// CommandActions связывает typed Command с теми же транзакционными app actions,
// которые вызывает GUI. Callbacks получают ctx и literal/численные параметры;
// возвращают исход операции без shell и частичного dispatch нескольких команд.
// Нужный callback обязателен, остальные могут быть nil.
type CommandActions struct {
	// Find ищет literal pattern по полному текущему root, включая hidden строки.
	Find func(context.Context, string) error
	// Change заменяет old на replacement; all выбирает весь root, false — next.
	Change func(context.Context, string, string, bool) error
	// Locate получает исходный номер строки с 1, не visible ordinal.
	Locate func(context.Context, uint64) error
	// Only/Exclude меняют видимость, не root/history; literal pattern не regexp.
	Only, Exclude func(context.Context, string) error
	// Context получает любой неотрицательный uint64 размер исходных соседей.
	Context func(context.Context, uint64) error
	// Reset снимает все ограничения видимости одной операцией.
	Reset func(context.Context) error
	// Columns управляет только ruler overlay, не текстом.
	Columns func(context.Context, command.ColumnsMode) error
}

// ExecuteCommand проверяет весь cmd до единственного dispatch. ctx и actions
// заимствуются до возврата; callbacks обязаны самостоятельно обеспечить atomic
// Commit/ReadOnly/resource contract общих действий. Возвращает ошибку без запуска
// другого callback или неявного повтора; invalid/cancel не изменяют root/history.
func ExecuteCommand(ctx context.Context, cmd command.Command, actions CommandActions) error {
	if ctx == nil {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cmd.Validate(); err != nil {
		return err
	}
	switch cmd.Kind {
	case command.Find:
		if actions.Find != nil {
			return actions.Find(ctx, cmd.Pattern)
		}
	case command.Change:
		if actions.Change != nil {
			return actions.Change(ctx, cmd.Pattern, cmd.Replacement, cmd.All)
		}
	case command.Locate:
		if actions.Locate != nil {
			return actions.Locate(ctx, cmd.Number)
		}
	case command.Only:
		if actions.Only != nil {
			return actions.Only(ctx, cmd.Pattern)
		}
	case command.Exclude:
		if actions.Exclude != nil {
			return actions.Exclude(ctx, cmd.Pattern)
		}
	case command.Context:
		if actions.Context != nil {
			return actions.Context(ctx, cmd.Number)
		}
	case command.ResetExcluded:
		if actions.Reset != nil {
			return actions.Reset(ctx)
		}
	case command.Columns:
		if actions.Columns != nil {
			return actions.Columns(ctx, cmd.Columns)
		}
	}
	return ErrInvalid
}
