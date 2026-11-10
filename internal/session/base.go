package session

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// BaseInput предоставляет readonly поток и наблюдаемую SourceMetadata(ctx).
// Метод возвращает метаданные того же открытого источника либо ошибку I/O/отмены.
type BaseInput interface {
	source.ReadAtBackend
	SourceMetadata(context.Context) (source.Metadata, error)
}

// EOLSummary хранит точные количества окончаний LF, CRLF и CR исходного текста.
type EOLSummary struct{ LF, CRLF, CR uint64 }

// BaseProgress сообщает Phase копирования/проверки и Processed/Total raw байтов.
type BaseProgress struct {
	Phase            string
	Processed, Total uint64
}

// PreparedBase связывает sealed Store, immutable Root и проверенную Version
// источника. UTF8Bytes/LineBreaks — точные агрегаты текста, EOL — счётчики
// исходных окончаний. WAL/manifest ещё не опубликованы.
type PreparedBase struct {
	Store                 *document.ImmutableStore
	Root                  *document.Root
	Version               source.SourceVersion
	UTF8Bytes, LineBreaks uint64
	EOL                   EOLSummary
}

// inspectBase сверяет readonly regular source с ожидаемой наблюдаемой версией без следования ссылкам.
func inspectBase(ctx context.Context, input BaseInput, expected source.SourceVersion) error {
	metadata, err := input.SourceMetadata(ctx)
	if err != nil {
		return err
	}
	if !metadata.Regular || metadata.Volume == source.VirtualVolume {
		return source.ErrNotRegular
	}
	if metadata.LinksFollowed {
		return source.ErrSymlink
	}
	if !metadata.Permissions.Readable {
		return source.ErrAccessDenied
	}
	version := source.SourceVersion{Generation: expected.Generation, Identity: metadata.Identity, Size: metadata.Size, Modified: metadata.Modified, HasFullHash: metadata.HasFullHash, FullHash: metadata.FullHash}
	if !metadata.Volume.Valid() || version.Validate() != nil {
		return source.ErrInvalidSource
	}
	if !expected.ObservedEqual(version) {
		return source.ErrStaleSource
	}
	return nil
}

// readBaseExact читает всю ограниченную порцию; короткое чтение означает изменение источника.
func readBaseExact(ctx context.Context, input source.ReadAtBackend, buffer []byte, offset uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := input.ReadAt(ctx, buffer, int64(offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n != len(buffer) {
		return source.ErrStaleSource
	}
	return nil
}

// PrepareBase всегда выбирает переносимую потоковую копию. Source остаётся
// read-only и пригодным для Browse; никакой Document не меняется этим методом.
// Только после durable WAL/manifest caller вправе AdoptPreparedBase в Edit.
// Два hash-прохода и metadata сравнение наблюдаемые, не CAS с чужим писателем.
func PrepareBase(ctx context.Context, input BaseInput, expected source.SourceVersion, builder *document.StoreBuilder, revision document.Revision, format document.Format, progress func(BaseProgress) error) (prepared *PreparedBase, failure error) {
	if ctx == nil || input == nil || builder == nil || expected.Validate() != nil || revision == 0 || format.Validate() != nil || builder.Encoding() != format.Encoding || builder.Kind() != document.BasePiece || builder.WrittenBytes() != 0 {
		return nil, document.ErrInvalid
	}
	defer func() {
		if prepared == nil {
			builder.Abort()
		}
	}()
	if err := inspectBase(ctx, input, expected); err != nil {
		return nil, err
	}
	preamble, err := source.Preamble(format)
	if err != nil {
		return nil, err
	}
	decoder, err := source.NewDecoder(format.Encoding, format.BOM)
	if err != nil {
		return nil, err
	}
	lines := source.NewLineCounter(1, uint64(len(preamble)))
	eol := EOLSummary{}
	countEnding := func(ending source.LineEnding, ok bool, err error) error {
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		var count *uint64
		switch ending.Kind {
		case document.LF:
			count = &eol.LF
		case document.CRLF:
			count = &eol.CRLF
		case document.CR:
			count = &eol.CR
		default:
			return document.ErrInvalid
		}
		*count, err = document.Add64(*count, 1)
		return err
	}
	emit := func(value source.DecodedRune) error { return countEnding(lines.Feed(value)) }
	var buffer [64 << 10]byte
	digest := sha256.New()
	for offset := uint64(0); offset < expected.Size; {
		count := min(uint64(len(buffer)), expected.Size-offset)
		if err = readBaseExact(ctx, input, buffer[:count], offset); err != nil {
			return nil, err
		}
		if err = decoder.Feed(ctx, buffer[:count], false, emit); err != nil {
			return nil, err
		}
		if _, err = builder.Append(ctx, buffer[:count]); err != nil {
			return nil, err
		}
		_, _ = digest.Write(buffer[:count])
		offset += count
		if progress != nil {
			if err = progress(BaseProgress{Phase: "Copy", Processed: offset, Total: expected.Size}); err != nil {
				return nil, err
			}
		}
	}
	if err = decoder.Feed(ctx, nil, true, emit); err != nil {
		return nil, err
	}
	if err = countEnding(lines.Finish()); err != nil {
		return nil, err
	}
	var copiedHash [sha256.Size]byte
	copy(copiedHash[:], digest.Sum(nil))
	if expected.HasFullHash && expected.FullHash != copiedHash {
		return nil, source.ErrStaleSource
	}
	if err = inspectBase(ctx, input, expected); err != nil {
		return nil, err
	}
	digest.Reset()
	for offset := uint64(0); offset < expected.Size; {
		count := min(uint64(len(buffer)), expected.Size-offset)
		if err = readBaseExact(ctx, input, buffer[:count], offset); err != nil {
			return nil, err
		}
		_, _ = digest.Write(buffer[:count])
		offset += count
		if progress != nil {
			if err = progress(BaseProgress{Phase: "Verify", Processed: offset, Total: expected.Size}); err != nil {
				return nil, err
			}
		}
	}
	if !equalHash(copiedHash, digest.Sum(nil)) {
		return nil, source.ErrStaleSource
	}
	if err = inspectBase(ctx, input, expected); err != nil {
		return nil, err
	}
	version := expected
	version.HasFullHash = true
	version.FullHash = copiedHash
	return finishBase(ctx, builder, revision, format, uint64(len(preamble)), version, decoder.Checkpoint().UTF8Offset.Value, lines.State().Line-1, eol, copiedHash)
}

// equalHash сравнивает полный SHA-256 с ровно 32 входными байтами.
func equalHash(expected [sha256.Size]byte, data []byte) bool {
	if len(data) != sha256.Size {
		return false
	}
	var actual [sha256.Size]byte
	copy(actual[:], data)
	return expected == actual
}

// finishBase запечатывает проверенный store и строит root с точными агрегатами без BOM в тексте.
func finishBase(ctx context.Context, builder *document.StoreBuilder, revision document.Revision, format document.Format, preamble uint64, version source.SourceVersion, utf8Bytes, lineBreaks uint64, eol EOLSummary, expectedHash [sha256.Size]byte) (*PreparedBase, error) {
	store, err := builder.Seal(ctx)
	if err != nil {
		return nil, err
	}
	descriptor := store.Descriptor()
	if descriptor.Bytes < preamble || descriptor.Hash != expectedHash {
		return nil, document.ErrCorruptPage
	}
	var stream document.PieceStream
	if descriptor.Bytes > preamble {
		piece, err := store.Piece(preamble, descriptor.Bytes-preamble, document.Count{Known: true, Value: utf8Bytes}, document.Count{Known: true, Value: lineBreaks})
		if err != nil {
			return nil, err
		}
		stream = document.PieceStream{Count: 1, Next: func(context.Context) (document.Piece, error) { return piece, nil }}
	}
	root, err := document.CreateRoot(ctx, builder.PageStore(), revision, format, stream)
	if err != nil {
		return nil, err
	}
	return &PreparedBase{Store: store, Root: root, Version: version, UTF8Bytes: utf8Bytes, LineBreaks: lineBreaks, EOL: eol}, nil
}

// PrepareEmptyBase создаёт пустую автономную базу под ctx через пустой
// builder вида BasePiece для revision/format. Возвращает PreparedBase либо
// ошибку аргументов, кодировки или I/O; до WAL/manifest документ не меняется.
func PrepareEmptyBase(ctx context.Context, builder *document.StoreBuilder, revision document.Revision, format document.Format) (prepared *PreparedBase, failure error) {
	if ctx == nil || builder == nil || revision == 0 || format.Validate() != nil || builder.Kind() != document.BasePiece || builder.Encoding() != format.Encoding || builder.WrittenBytes() != 0 {
		return nil, document.ErrInvalid
	}
	defer func() {
		if prepared == nil {
			builder.Abort()
		}
	}()
	preamble, err := source.Preamble(format)
	if err != nil {
		return nil, err
	}
	if _, err = builder.Append(ctx, preamble); err != nil {
		return nil, err
	}
	return finishBase(ctx, builder, revision, format, uint64(len(preamble)), source.SourceVersion{}, 0, 0, EOLSummary{}, sha256.Sum256(preamble))
}
