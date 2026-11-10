package session

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// StoreFile принадлежит I/O owner. Close error не подтверждает выход worker:
// физические leases сохраняются до отдельного подтверждения Close/Wait.
type StoreFile interface {
	document.PageBackend
	Close(context.Context) error
}

// StoreOpener открывает readonly файл проверенного descriptor под ctx.
// Возвращает StoreFile с обязанностью Close либо ошибку; file может быть
// ненулевым при ошибке, его очистка всё равно обязательна.
type StoreOpener func(context.Context, document.StoreDescriptor) (StoreFile, error)

// CatalogueResolver связывает immutable metadata index с файлами State worker.
// Open выдаёт read-only capability из защищённого каталога по Kind/ID/Generation,
// а не интерпретирует пользовательский путь. Сами stores в RAM не удерживаются.
type CatalogueResolver struct {
	Pages     *document.PageStore
	Catalogue *document.StoreCatalogue
	Open      StoreOpener
}

// withDescriptor открывает store, сверяет seal и закрывает файл после callback, объединяя ошибки.
func (r CatalogueResolver) withDescriptor(ctx context.Context, descriptor document.StoreDescriptor, consume func(*document.ImmutableStore) error) (failure error) {
	if ctx == nil || r.Pages == nil || r.Catalogue == nil || r.Open == nil || consume == nil {
		return document.ErrInvalid
	}
	file, err := r.Open(ctx, descriptor)
	if file != nil {
		defer func() { failure = errors.Join(failure, file.Close(ctx)) }()
	}
	if err != nil {
		return err
	}
	if file == nil {
		return document.ErrInvalid
	}
	store, err := document.OpenImmutableStore(ctx, r.Pages, file, descriptor.Seal)
	if err != nil {
		return err
	}
	if store.Descriptor() != descriptor {
		return document.ErrStale
	}
	return consume(store)
}

// WithPiece находит descriptor для piece в r.Catalogue под ctx и вызывает
// consume с заимствованным immutable store. Возвращает ошибку поиска, проверки,
// I/O, consume или Close; callback не должен сохранять файл после возврата.
func (r CatalogueResolver) WithPiece(ctx context.Context, piece document.Piece, consume func(*document.ImmutableStore) error) error {
	if ctx == nil || r.Catalogue == nil {
		return document.ErrInvalid
	}
	descriptor, err := r.Catalogue.ResolvePiece(ctx, piece)
	if err != nil {
		return err
	}
	return r.withDescriptor(ctx, descriptor, consume)
}

// StoreVerification адресует StoreID/Generation; Bytes/Total задают
// прогресс полной hash-проверки raw байтов этого store.
type StoreVerification struct{ StoreID, Generation, Bytes, Total uint64 }

// VerifyAll проверяет полный raw SHA каждого catalogue entry ровно один раз,
// включая пустую автономную базу. До успеха recovery draft не публикуется.
// Для compaction после этого достаточно ResolvePiece, без hash всего store
// повторно для каждого фрагмента; caller всё время удерживает immutable leases.
func (r CatalogueResolver) verifyDescriptor(ctx context.Context, descriptor document.StoreDescriptor, progress func(StoreVerification) error) error {
	verifyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	return r.withDescriptor(ctx, descriptor, func(store *document.ImmutableStore) error {
		var progressFailure error
		report := func(bytes uint64) {
			if progress != nil && progressFailure == nil {
				progressFailure = progress(StoreVerification{StoreID: descriptor.ID, Generation: descriptor.Generation, Bytes: bytes, Total: descriptor.Bytes})
				if progressFailure != nil {
					cancel()
				}
			}
		}
		err := store.Verify(verifyCtx, report)
		if err == nil && descriptor.Bytes == 0 {
			report(0)
		}
		return errors.Join(err, progressFailure)
	})
}

// VerifyAll проверяет полный SHA-256 каждого store каталога r под ctx.
// Необязательный progress получает StoreVerification и может прервать проход.
// Возвращает ошибку аргументов, I/O/hash, callback или отмены; immutable
// физические поколения должны удерживаться владельцем весь проход.
func (r CatalogueResolver) VerifyAll(ctx context.Context, progress func(StoreVerification) error) error {
	if ctx == nil || r.Catalogue == nil {
		return document.ErrInvalid
	}
	return r.Catalogue.Walk(ctx, func(descriptor document.StoreDescriptor) error { return r.verifyDescriptor(ctx, descriptor, progress) })
}
