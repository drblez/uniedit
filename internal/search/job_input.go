package search

import (
	"context"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// JobInput закрепляет один источник полного поиска. Все callbacks синхронны,
// файловый reader/resolver принадлежат controlled worker, не GUI.
type JobInput struct {
	// Version/Format/Bytes описывают исходный снимок; Bytes включает BOM у файла,
	// у root — логический размер raw pieces без preamble документа.
	Version SearchVersion
	Format  document.Format
	Bytes   uint64
	// Coordinates переводит совпадения в исходные DocPosition без полного индекса.
	Coordinates Coordinates
	// PrefixReader проверяет весь прежний raw префикс только после restart.
	PrefixReader PrefixReader
	// Verify проверяет актуальную версию перед чтением/Commit; ошибка не означает Completed.
	Verify func(context.Context) error
	// Scan читает с начала либо checkpoint и передаёт реальные raw chunks observer
	// до line callbacks. emit заимствует PreparedLine до возврата.
	Scan func(ctx context.Context, checkpoint *Checkpoint, observer func(uint64, []byte) error, emit func(PreparedLine) error) error
	// DecoderAt создаёт состояние следующего символа полной line; RootPosition
	// ненулевая только для root, где каждый piece имеет собственный codec offset.
	DecoderAt func(ctx context.Context, line PreparedLine) (source.DecoderState, document.DocPosition, error)
}

// nextUTF8 возвращает глобальный offset после текста и исходного окончания строки.
func nextUTF8(line PreparedLine) (uint64, error) {
	value, err := document.Add64(line.UTF8Start, line.Bytes)
	if err != nil {
		return 0, err
	}
	ending := uint64(0)
	if line.EOL == document.CRLF {
		ending = 2
	} else if line.EOL == document.CR || line.EOL == document.LF {
		ending = 1
	}
	return document.Add64(value, ending)
}

// NewFileInput создаёт JobInput без чтения/полной копии файла. version содержит
// SourceVersion, rootID адресует SourceRoot, format — выбранный strict codec,
// reader/verify/scratch заимствуются до конца Run. verify обязан проверить текущие
// метаданные того же открытого объекта и пути через worker. Возвращает input либо
// ошибку контракта; reader/descriptors остаются у вызывающего.
func NewFileInput(version SearchVersion, rootID document.RootID, format document.Format, reader PrefixReader, verify func(context.Context) error, scratch LineScratch) (JobInput, error) {
	if version.Source == nil || version.Source.Validate() != nil || rootID == 0 || format.Validate() != nil || reader == nil || verify == nil {
		return JobInput{}, ErrInvalid
	}
	copySource := *version.Source
	version.Source = &copySource
	version.RootID = rootID
	if version.Revision == 0 {
		version.Revision = document.Revision(copySource.Generation)
	}
	preamble, err := source.Preamble(format)
	if err != nil || uint64(len(preamble)) > copySource.Size {
		return JobInput{}, ErrInvalid
	}
	input := JobInput{Version: version, Format: format, Bytes: copySource.Size, Coordinates: FileCoordinates{RootID: rootID, Format: format, Size: copySource.Size}, PrefixReader: reader, Verify: verify}
	input.DecoderAt = func(ctx context.Context, line PreparedLine) (source.DecoderState, document.DocPosition, error) {
		if err := ctx.Err(); err != nil {
			return source.DecoderState{}, document.DocPosition{}, err
		}
		next, err := nextUTF8(line)
		if err != nil {
			return source.DecoderState{}, document.DocPosition{}, err
		}
		return source.DecoderState{Encoding: format.Encoding, BOM: format.BOM, BOMDone: true, InputOffset: line.NextRaw, UTF8Offset: document.Count{Known: true, Value: next}}, document.DocPosition{}, nil
	}
	input.Scan = func(ctx context.Context, checkpoint *Checkpoint, observer func(uint64, []byte) error, emit func(PreparedLine) error) error {
		decoder, err := source.NewDecoder(format.Encoding, format.BOM)
		if err != nil {
			return err
		}
		rawStart, utf8Start, lineNumber := uint64(len(preamble)), uint64(0), uint64(1)
		offset := uint64(0)
		if checkpoint != nil {
			if checkpoint.valid() != nil || checkpoint.Format != format || checkpoint.RootPosition != (document.DocPosition{}) || !sameSearchVersion(checkpoint.Version, version) || !checkpoint.Decoder.UTF8Offset.Known {
				return ErrCheckpointCorrupt
			}
			decoder, err = source.RestoreDecoder(checkpoint.Decoder)
			if err != nil {
				return err
			}
			rawStart, offset, utf8Start, lineNumber = checkpoint.ConfirmedRaw, checkpoint.ConfirmedRaw, checkpoint.Decoder.UTF8Offset.Value, checkpoint.Lines.Line
		}
		if format.Encoding == document.UTF8 {
			return scanUTF8FileLines(ctx, reader, copySource.Size, decoder.Checkpoint(), lineNumber, scratch, observer, emit)
		}
		parser := newLineParser(ctx, rawStart, utf8Start, lineNumber, scratch, emit)
		buffer := make([]byte, lineBufferBytes)
		for offset < copySource.Size {
			if err := ctx.Err(); err != nil {
				return err
			}
			count := min(uint64(len(buffer)), copySource.Size-offset)
			n, err := reader.ReadAt(ctx, buffer[:count], int64(offset))
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if n != int(count) {
				return source.ErrStaleSource
			}
			if observer != nil {
				if err = observer(offset, buffer[:n]); err != nil {
					return err
				}
			}
			if err = decoder.Feed(ctx, buffer[:n], false, parser.consume); err != nil {
				return err
			}
			offset += uint64(n)
		}
		if err = decoder.Feed(ctx, nil, true, parser.consume); err != nil {
			return err
		}
		return parser.finish()
	}
	return input, nil
}

// NewRootInput создаёт input единственного pinned root без prepass или копирования
// всего текста. version содержит DocumentID/RootID/revision без Source, root и
// resolver/scratch заимствуются до конца Run. Возвращает input либо ошибку версий;
// вызывающий удерживает RootSnapshot и освобождает его после завершения I/O owner.
func NewRootInput(version SearchVersion, root *document.Root, resolver source.PieceResolver, scratch LineScratch) (JobInput, error) {
	if root == nil || resolver == nil || version.Source != nil || version.DocumentID == 0 || version.RootID != root.ID() || version.Revision == 0 {
		return JobInput{}, ErrInvalid
	}
	input := JobInput{Version: version, Format: root.Format(), Bytes: root.Stats().StoredBytes, Coordinates: &RootCoordinates{Root: root}, PrefixReader: source.RootRawReader{Root: root, Resolver: resolver}, Verify: func(ctx context.Context) error { return ctx.Err() }}
	input.Scan = func(ctx context.Context, checkpoint *Checkpoint, observer func(uint64, []byte) error, emit func(PreparedLine) error) error {
		if checkpoint == nil {
			return ScanRootLines(ctx, root, resolver, scratch, observer, emit)
		}
		return ScanRootLinesFrom(ctx, root, resolver, scratch, *checkpoint, observer, emit)
	}
	input.DecoderAt = func(ctx context.Context, line PreparedLine) (source.DecoderState, document.DocPosition, error) {
		position, err := root.PositionAtStoredOffset(ctx, line.NextRaw)
		if err != nil {
			return source.DecoderState{}, document.DocPosition{}, err
		}
		encoding, offset := root.Format().Encoding, uint64(0)
		if root.Stats().Pieces != 0 {
			piece, err := root.PieceAt(ctx, position)
			if err != nil {
				return source.DecoderState{}, document.DocPosition{}, err
			}
			encoding, offset = piece.Encoding, piece.Start+position.Offset
		}
		decoder, err := source.NewPieceDecoder(encoding, offset)
		if err != nil {
			return source.DecoderState{}, document.DocPosition{}, err
		}
		state := decoder.Checkpoint()
		next, err := nextUTF8(line)
		if err != nil {
			return source.DecoderState{}, document.DocPosition{}, err
		}
		state.UTF8Offset = document.Count{Known: true, Value: next}
		return state, position, nil
	}
	return input, nil
}
