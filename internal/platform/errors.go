package platform

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"os"
)

// ClassifyError переводит err в безопасный закрытый код диагностики.
// Возвращает категорию отмены, лимита, прав, источника, кодировки, памяти
// или IOFailure; текст err и пути в результат не включаются.
func ClassifyError(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "Cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "TimeLimit"
	case errors.Is(err, ErrDiskSpace) || noSpaceError(err):
		return "NoSpace"
	case errors.Is(err, os.ErrPermission) || errors.Is(err, ErrPermissions) || errors.Is(err, source.ErrAccessDenied):
		return "AccessDenied"
	// Windows NtCreateFile возвращает NTSTATUS, который os.ErrNotExist не распознаёт:
	// без notFoundError отсутствующий путь давал IOFailure, и Follow не видел Missing.
	case errors.Is(err, os.ErrNotExist) || notFoundError(err):
		return "NotFound"
	case errors.Is(err, source.ErrSymlink) || errors.Is(err, source.ErrNotRegular) || errors.Is(err, source.ErrOutsideScope):
		return "UnsafeSource"
	case errors.Is(err, source.ErrStaleSource):
		return "StaleSource"
	case errors.Is(err, source.ErrInvalidEncoding) || errors.Is(err, source.ErrBOM) || errors.Is(err, source.ErrUnrepresentable):
		return "InvalidEncoding"
	case errors.Is(err, ErrInvalid) || errors.Is(err, source.ErrInvalidPath) || errors.Is(err, source.ErrInvalidSource):
		return "InvalidRequest"
	case errors.Is(err, ErrMemoryUnknown):
		return "NoMemory"
	default:
		return "IOFailure"
	}
}
