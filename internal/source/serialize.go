package source

import (
	"context"
	"errors"
	"io"
	"sync/atomic"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// Один codec принадлежит одной операции; buffers переиспользуются между pieces.
type RootSerializer struct {
	// resolver удерживает один immutable store на callback; input/output — fixed buffers.
	resolver      PieceResolver
	input, output [64 << 10]byte
	// busy отвергает параллельное использование одних codec buffers.
	busy atomic.Bool
}

// NewRootSerializer принимает обязательный заимствованный resolver immutable
// pieces и возвращает последовательный serializer либо document.ErrInvalid.
// Два buffers по 64 КиБ принадлежат результату, caller заранее допускает RAM.
// Файлов и полный массив pieces constructor не открывает.
func NewRootSerializer(resolver PieceResolver) (*RootSerializer, error) {
	if resolver == nil {
		return nil, document.ErrInvalid
	}
	return &RootSerializer{resolver: resolver}, nil
}

// Preamble принимает format и возвращает owned BOM bytes либо nil без BOM.
// Неверный format даёт ErrInvalidEncoding; исходный piece текст не преобразуется.
func (*RootSerializer) Preamble(format document.Format) ([]byte, error) { return Preamble(format) }

// WriteRange сохраняет raw bytes при прежней кодировке, включая смешанные EOL.
// Другая целевая кодировка кодируется строго; ошибка не разрешает публикацию temp.
// Все buffers фиксированы, длина исходного файла/строки в бюджет не входит.
// WriteRange принимает ctx, checked raw диапазон, целевой format и синхронный
// emit заимствованных bytes. Возвращает первую ошибку параметров/версии/чтения/
// codec/emit или Busy при одновременном использовании serializer. Прежняя
// encoding сохраняет raw bytes/EOL, иная строго кодируется без подстановок;
// частично записанный temp при отказе нельзя публиковать как полный файл.
func (c *RootSerializer) WriteRange(ctx context.Context, raw document.RawRange, format document.Format, emit func([]byte) error) error {
	if c == nil || ctx == nil || c.resolver == nil || emit == nil || format.Validate() != nil {
		return document.ErrInvalid
	}
	if !c.busy.CompareAndSwap(false, true) {
		return document.ErrBusy
	}
	defer c.busy.Store(false)
	return c.resolver.WithPiece(ctx, raw.Piece, func(store *document.ImmutableStore) error {
		if err := checkResolvedPiece(store, raw.Piece); err != nil {
			return err
		}
		decoder, err := NewPieceDecoder(raw.Piece.Encoding, raw.Piece.Start)
		if err != nil {
			return err
		}
		input, output := c.input[:], c.output[:]
		used := 0
		flush := func() error {
			if used == 0 {
				return nil
			}
			if err := emit(output[:used]); err != nil {
				return err
			}
			used = 0
			return nil
		}
		decode := func(value DecodedRune) error {
			if raw.Piece.Encoding == format.Encoding {
				return nil
			}
			// При прежней кодировке недопустимые единицы сохраняются raw-путём
			// побайтно. UTF-8 принимает их байтами проекции, как показывает их
			// редактор (документ переводится в UTF-8 при непредставимой вставке);
			// в остальных кодировках их исходные байты не представимы.
			var scalar [4]byte
			n := 0
			if value.Invalid != 0 {
				if format.Encoding != document.UTF8 {
					return ErrUnrepresentable
				}
				n = len(value.AppendUTF8(scalar[:0]))
			} else {
				var err error
				if n, err = encodeScalar(format.Encoding, value.Value, &scalar); err != nil {
					return err
				}
			}
			if len(output)-used < n {
				if err = flush(); err != nil {
					return err
				}
			}
			used += copy(output[used:], scalar[:n])
			return nil
		}
		for offset := uint64(0); offset < raw.Piece.Length; {
			if err := ctx.Err(); err != nil {
				return err
			}
			count := min(uint64(len(input)), raw.Piece.Length-offset)
			n, err := store.ReadAt(ctx, input[:count], int64(raw.Piece.Start+offset))
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if uint64(n) != count {
				return io.ErrUnexpectedEOF
			}
			offset += count
			if err = decoder.Feed(ctx, input[:n], offset == raw.Piece.Length, decode); err != nil {
				return err
			}
			if raw.Piece.Encoding == format.Encoding {
				if err = emit(input[:n]); err != nil {
					return err
				}
			}
		}
		return flush()
	})
}
