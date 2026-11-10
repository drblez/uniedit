package platform

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"sync"
)

// RefreshMetadata повторяет Stat открытого f под ctx и обновляет cached metadata.
// Возвращает копию наблюдения либо ошибку I/O/ErrClosed; full hash и проверка
// ожидаемой SourceVersion остаются у coordinator, путь заново не открывается.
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

// LocalFile владеет readonly data и временным parent при подготовке.
// Mutex защищает ready/metadata; ошибка подготовки/Close сохраняет owner
// до подтверждённого Close/Wait, сама отмена файл не освобождает.
type LocalFile struct {
	mu       sync.Mutex
	data     *StateFile
	parent   *StateDir
	metadata source.Metadata
	ready    bool
}

// ReadAt читает из f в p под ctx по signed byte offset, порцией до 256 КиБ.
// Возвращает число байтов и ошибку I/O/EOF либо ErrClosed; права readonly,
// буфер p не удерживается после возврата.
func (f *LocalFile) ReadAt(ctx context.Context, p []byte, offset int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ready {
		return 0, ErrClosed
	}
	return f.data.ReadAt(ctx, p, offset)
}

// Size возвращает текущую длину открытого f в байтах под ctx либо ошибку
// I/O/ErrClosed. Согласованность с прежней SourceVersion проверяет caller.
func (f *LocalFile) Size(ctx context.Context) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ready {
		return 0, ErrClosed
	}
	return f.data.Size(ctx)
}

// Metadata возвращает копию последнего наблюдения f без нового Stat.
// Актуальность и полноту hash нужно проверять отдельно.
func (f *LocalFile) Metadata() source.Metadata { f.mu.Lock(); defer f.mu.Unlock(); return f.metadata }

// Close запрещает новые обращения к f и закрывает data/parent под ctx.
// Возвращает объединённые ошибки Close; ошибка не подтверждает физическое
// освобождение worker и не разрешает удалять удерживаемые файлы.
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

// LocalInspector открывает readonly источник через Gate, считывает metadata
// и подтверждает Close перед возвратом; текст файла не загружает.
type LocalInspector struct{ Gate IOGate }

// Inspect наблюдает обычный файл path под ctx через Gate i. Возвращает
// source.Metadata либо ошибку пути/ссылки/прав/I/O/Close; файл не остаётся
// у caller, полный hash не вычисляется.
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
