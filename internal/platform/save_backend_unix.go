//go:build linux || darwin

package platform

import "context"

// OpenNativeSave открывает backend назначения path для операции id под ctx
// через gate; recorder фиксирует evidence до/после изменения имён. Возвращает
// NativeSave либо ошибку пути/тома/прав/I/O. Ненулевой backend при ошибке
// требует Close/Wait; создание temp и публикация выполняются позднее.
func OpenNativeSave(ctx context.Context, gate IOGate, path string, id uint64, recorder SaveRecorder) (NativeSave, error) {
	backend, err := OpenUnixSave(ctx, gate, path, id, recorder)
	if backend == nil {
		return nil, err
	}
	return backend, err
}
