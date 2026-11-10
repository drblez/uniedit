package structured

import (
	"context"
	"io"
)

// ValidateJSONLines проверяет каждую непустую физическую строку input отдельно.
// ctx/opts управляют отменой/ресурсами; исходные Line/Column включают пустые строки.
// Возвращает ошибку первой записи, не превращая её физический номер в ordinal записи.
func ValidateJSONLines(ctx context.Context, input io.Reader, opts JSONOptions) error {
	opts.Lines = true
	return ValidateJSON(ctx, input, opts)
}

// FormatJSONLines пишет по одному компактному значению на строку в output draft,
// пропуская пустые строки. ctx/opts управляют отменой/ресурсами; все лексемы и их
// порядок сохраняются. При ошибке caller обязан отбросить весь незавершённый output.
func FormatJSONLines(ctx context.Context, input io.Reader, output io.Writer, opts JSONOptions) error {
	opts.Lines = true
	return FormatJSON(ctx, input, output, opts)
}
