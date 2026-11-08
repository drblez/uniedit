//go:build windows

package platform

import "context"

func OpenNativeSave(ctx context.Context, gate IOGate, path string, id uint64, recorder SaveRecorder) (NativeSave, error) {
	backend, err := OpenWindowsSave(ctx, gate, path, id, recorder)
	if backend == nil {
		return nil, err
	}
	return backend, err
}
