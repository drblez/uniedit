package structured

import (
	"context"
	"io"
)

// FormatJSON пишет UTF-8 форматированный draft в output без преобразования
// чисел/ключей/escapes. ctx и opts управляют отменой/admission/JSONL. При ошибке
// output может содержать только неопубликованный префикс; caller обязан его отбросить.
// Ошибка записи, грамматики или ресурса запрещает общий Commit документа.
func FormatJSON(ctx context.Context, input io.Reader, output io.Writer, opts JSONOptions) error {
	return processJSON(ctx, input, output, opts, true)
}
