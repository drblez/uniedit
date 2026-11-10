package result

import (
	"container/list"
	"context"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// DiscardDraft отбрасывает только собственный неподтверждённый payload после
// определённого отказа декодирования источника. ctx ограничивает I/O; expected
// обязан совпадать с последней опубликованной durable границей. Возвращает ошибку
// при failed writer, active ranges, изменившихся файлах или усечении/Sync.
// Это не restart: прежний owner жив, все его I/O завершились, новых Commit нет,
// читатели/pins видят только expected. После неопределённого I/O нужен Resume/Wait.
func (s *Store) DiscardDraft(ctx context.Context, expected Boundary) error {
	if s == nil || ctx == nil {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.mutable(); err != nil {
		return err
	}
	if s.activeRanges != nil || s.boundary != expected {
		return ErrInvalid
	}
	file, ok := s.files.Payload.(shrinkBackend)
	metadata, metadataOK := s.files.Metadata.(shrinkBackend)
	if !ok || len(s.indexBuffer) > 0 && !metadataOK {
		return ErrInvalid
	}
	// У healthy writer payload и staged metadata могут опережать Commit.
	// Index ещё не записан; неожиданный хвост требует отдельного обследования.
	metadataBytes := expected.MetadataBytes
	if len(s.indexBuffer) > 0 {
		metadataBytes = s.staged.MetadataBytes
	}
	for _, item := range []struct {
		file document.PageBackend
		size uint64
	}{{s.files.Metadata, metadataBytes}, {s.files.Index, expected.IndexBytes}, {s.files.Payload, s.flushed}} {
		size, err := item.file.Size(ctx)
		if err != nil {
			return err
		}
		if size != item.size {
			return ErrCorrupt
		}
	}
	s.failed = true
	if len(s.indexBuffer) > 0 {
		if err := metadata.Shrink(ctx, expected.MetadataBytes); err != nil {
			return err
		}
		if err := metadata.Sync(ctx); err != nil {
			return err
		}
	}
	if err := file.Shrink(ctx, expected.PayloadBytes); err != nil {
		return err
	}
	if err := file.Sync(ctx); err != nil {
		return err
	}
	s.payloadBuffer = s.payloadBuffer[:0]
	s.recentPayload = s.recentPayload[:0]
	s.recentRef = PayloadRef{}
	s.recentRead = s.recentRead[:0]
	s.recentReadRef = PayloadRef{}
	s.havePageHint = false
	s.indexBuffer = s.indexBuffer[:0]
	s.staged = Boundary{}
	// Удаляем также кэш draft-пакетов: после discard их ordinal может использоваться
	// для другой строки следующего источника того же healthy writer.
	s.cache = make(map[uint64]*list.Element)
	s.lru = list.New()
	s.cacheBytes = 1 << 20
	s.written, s.flushed, s.failed = expected.PayloadBytes, expected.PayloadBytes, false
	return nil
}
