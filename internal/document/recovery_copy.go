package document

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
)

// MetadataCopy описывает проверенную копию: Bytes — длина полных страниц,
// TailIgnored — неперенесённый оборванный хвост, SHA256 — hash скопированных байтов.
type MetadataCopy struct {
	Bytes, TailIgnored uint64
	SHA256             [32]byte
}

// CloneRecoveryPages переносит полный prefix metadata после Wait прежнего writer.
// Оборванный хвост не копируется и не усекается в оригинале. Source readonly,
// destination новый собственный файл. Даже orphan bytes могут быть скопированы:
// готовность доказывают защищённые refs/GraphVerifier, не факт физической копии.
// Так replay может append-ить новый catalogue, сохраняя прежние ID всех refs.
func (s *PageStore) CloneRecoveryPages(ctx context.Context, destination PageBackend, progress func(uint64, uint64) error) (result MetadataCopy, failure error) {
	if s == nil || ctx == nil || destination == nil {
		return result, ErrInvalid
	}
	stats := s.Stats()
	if !stats.ReadOnly {
		return result, ErrReadOnly
	}
	size, err := destination.Size(ctx)
	if err != nil {
		return result, err
	}
	if size != 0 {
		return result, ErrInvalid
	}
	total := stats.Pages * PageBytes
	digest := sha256.New()
	var buffer [64 << 10]byte
	for offset := uint64(0); offset < total; {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		count := min(uint64(len(buffer)), total-offset)
		n, err := s.backend.ReadAt(ctx, buffer[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return result, err
		}
		if uint64(n) != count {
			return result, io.ErrUnexpectedEOF
		}
		n, err = destination.WriteAt(ctx, buffer[:count], int64(offset))
		if err != nil {
			return result, err
		}
		if uint64(n) != count {
			return result, io.ErrShortWrite
		}
		_, _ = digest.Write(buffer[:count])
		offset += count
		if progress != nil {
			if err = progress(offset, total); err != nil {
				return result, err
			}
		}
	}
	if err = destination.Sync(ctx); err != nil {
		return result, err
	}
	result.Bytes = total
	result.TailIgnored = stats.TailBytes
	copy(result.SHA256[:], digest.Sum(nil))
	digest.Reset()
	actual, err := destination.Size(ctx)
	if err != nil {
		return result, err
	}
	if actual != total {
		return result, ErrCorruptPage
	}
	for offset := uint64(0); offset < total; {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		count := min(uint64(len(buffer)), total-offset)
		n, err := destination.ReadAt(ctx, buffer[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return result, err
		}
		if uint64(n) != count {
			return result, io.ErrUnexpectedEOF
		}
		_, _ = digest.Write(buffer[:count])
		offset += count
	}
	var hash [32]byte
	copy(hash[:], digest.Sum(nil))
	if hash != result.SHA256 {
		return result, ErrCorruptPage
	}
	return result, nil
}

// ReadOnlyView сохраняет физическую привязку backend; caller держит generation
// pin. Новые append pages могут появиться, но прежние refs не изменяются.
func (s *PageStore) ReadOnlyView(ctx context.Context, cacheBytes uint64) (*PageStore, error) {
	if s == nil || ctx == nil {
		return nil, ErrInvalid
	}
	return OpenRecoveryPageStore(ctx, s.backend, cacheBytes)
}
