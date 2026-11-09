package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// currentVersion проверяет полный hash до явно подтверждённой перезаписи.
// Двойная metadata проверка обнаруживает наблюдаемое изменение и не обещает CAS.
func (o *desktopOwner) currentVersion(ctx context.Context, path string) (version source.SourceVersion, failure error) {
	file, err := o.pool.OpenSource(ctx, worker.ViewportRole, path, []worker.ResourceKey{{Generation: 1}})
	if file != nil {
		defer func() { failure = errors.Join(failure, file.Close(ctx)) }()
	}
	if err != nil {
		return version, err
	}
	before, err := file.SourceMetadata(ctx)
	if err != nil {
		return version, err
	}
	digest := sha256.New()
	buffer := make([]byte, 64<<10)
	for offset := uint64(0); offset < before.Size; {
		count := min(uint64(len(buffer)), before.Size-offset)
		n, err := file.ReadAt(ctx, buffer[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return version, err
		}
		if uint64(n) != count {
			return version, source.ErrStaleSource
		}
		_, _ = digest.Write(buffer[:n])
		offset += uint64(n)
	}
	after, err := file.SourceMetadata(ctx)
	if err != nil {
		return version, err
	}
	version = source.SourceVersion{Generation: 1, Identity: before.Identity, Size: before.Size, Modified: before.Modified, HasFullHash: true}
	copy(version.FullHash[:], digest.Sum(nil))
	actual := source.SourceVersion{Generation: 1, Identity: after.Identity, Size: after.Size, Modified: after.Modified}
	if !version.ObservedEqual(actual) {
		return source.SourceVersion{}, source.ErrStaleSource
	}
	return version, nil
}
