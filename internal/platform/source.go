package platform

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"sync"
)

// LocalFile — только чтение обычного файла. Владелец parent сохраняется и при
// ошибке подготовки/Close; дескриптор освобождается только подтверждённым исходом.
func (f *LocalFile) RefreshMetadata(ctx context.Context) (source.Metadata, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ready {
		return source.Metadata{}, ErrClosed
	}
	metadata, err := refreshLocalMetadata(ctx, f)
	if err != nil {
		return source.Metadata{}, err
	}
	f.metadata = metadata
	return metadata, nil
}

type LocalFile struct {
	mu       sync.Mutex
	data     *StateFile
	parent   *StateDir
	metadata source.Metadata
	ready    bool
}

func (f *LocalFile) ReadAt(ctx context.Context, p []byte, offset int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ready {
		return 0, ErrClosed
	}
	return f.data.ReadAt(ctx, p, offset)
}
func (f *LocalFile) Size(ctx context.Context) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ready {
		return 0, ErrClosed
	}
	return f.data.Size(ctx)
}
func (f *LocalFile) Metadata() source.Metadata { f.mu.Lock(); defer f.mu.Unlock(); return f.metadata }
func (f *LocalFile) Close(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ready = false
	var failures []error
	if f.data != nil {
		if err := f.data.Close(ctx); err != nil {
			failures = append(failures, err)
		}
	}
	if f.parent != nil {
		if err := f.parent.Close(ctx); err != nil {
			failures = append(failures, err)
		}
	}
	return safeError(errors.Join(failures...))
}

type LocalInspector struct{ Gate IOGate }

func (i LocalInspector) Inspect(ctx context.Context, path string) (source.Metadata, error) {
	file, err := OpenLocalSource(ctx, i.Gate, path)
	if file == nil {
		return source.Metadata{}, err
	}
	if err != nil {
		return source.Metadata{}, errors.Join(err, file.Close(ctx))
	}
	metadata := file.Metadata()
	if err = file.Close(ctx); err != nil {
		return source.Metadata{}, err
	}
	return metadata, nil
}
