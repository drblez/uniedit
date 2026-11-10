package source

import (
	"context"
	"errors"
	"io"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// UTF8Validator проверяет chunks без копии текста и без callback на каждый ASCII
// символ. Единственный переносимый хвост занимает не более четырёх bytes.
type UTF8Validator struct {
	// tail/used хранят единственный незавершённый Unicode scalar.
	tail [utf8.UTFMax]byte
	used int
	// failed запрещает продолжение после malformed/truncated потока.
	failed bool
}

// Feed проверяет заимствованные data и переносит неполный scalar до следующей
// порции. final требует отсутствия хвоста. Возвращает ErrInvalidEncoding при
// malformed/truncated UTF-8 и запоминает отказ; вход не изменяется и не сохраняется
// целиком. Пустая порция допустима для завершения потока.
func (v *UTF8Validator) Feed(data []byte, final bool) error {
	if v.failed {
		return ErrInvalidEncoding
	}
	fail := func() error { v.failed = true; return ErrInvalidEncoding }
	for v.used != 0 && len(data) != 0 {
		v.tail[v.used] = data[0]
		v.used++
		data = data[1:]
		if utf8.FullRune(v.tail[:v.used]) {
			r, n := utf8.DecodeRune(v.tail[:v.used])
			if r == utf8.RuneError && n == 1 || n != v.used {
				return fail()
			}
			v.used = 0
		}
	}
	if len(data) != 0 {
		end := len(data)
		start := end - 1
		for start > 0 && !utf8.RuneStart(data[start]) && end-start < utf8.UTFMax {
			start--
		}
		if !utf8.FullRune(data[start:]) {
			copy(v.tail[:], data[start:])
			v.used = end - start
			end = start
		}
		if !utf8.Valid(data[:end]) {
			return fail()
		}
	}
	if final && v.used != 0 {
		return fail()
	}
	return nil
}

// ReadRootUTF8 отдаёт проекцию UTF-8 без BOM, сохраняя EOL. UTF-8 raw spans идут
// напрямую без проверки, потому что их проекция совпадает с исходными байтами,
// включая недопустимые; legacy/UTF-16 декодируются в один ограниченный выходной
// буфер с недопустимыми единицами по правилу проекции.
// ctx ограничивает I/O; p задаёт текущий immutable root, span — его полуоткрытый
// raw диапазон, resolver открывает stores, emit заимствует ≤64 КиБ до возврата.
// Возвращает ошибки границ/кодировки/I/O/callback без изменения root.
func ReadRootUTF8(ctx context.Context, p *document.Provenance, span document.DocRange, resolver PieceResolver, emit func([]byte) error) error {
	if emit == nil {
		return document.ErrInvalid
	}
	if err := checkRootRange(ctx, p, span, resolver); err != nil {
		return err
	}
	var rawBuffer [64 << 10]byte
	return p.WalkRange(ctx, span, func(raw document.RawRange) error {
		return resolver.WithPiece(ctx, raw.Piece, func(store *document.ImmutableStore) error {
			if err := checkResolvedPiece(store, raw.Piece); err != nil {
				return err
			}
			var decoder *Decoder
			var output []byte
			if raw.Piece.Encoding != document.UTF8 {
				var err error
				decoder, err = NewPieceDecoder(raw.Piece.Encoding, raw.Piece.Start)
				if err != nil {
					return err
				}
				output = make([]byte, 0, 64<<10)
			}
			flush := func() error {
				if len(output) == 0 {
					return nil
				}
				err := emit(output)
				output = output[:0]
				return err
			}
			// Недопустимая единица выдаётся байтами проекции, а не U+FFFD.
			decoded := func(value DecodedRune) error {
				if len(output)+value.Len() > cap(output) {
					if err := flush(); err != nil {
						return err
					}
				}
				output = value.AppendUTF8(output)
				return nil
			}
			for offset := uint64(0); offset < raw.Piece.Length; {
				count := min(uint64(len(rawBuffer)), raw.Piece.Length-offset)
				n, err := store.ReadAt(ctx, rawBuffer[:count], int64(raw.Piece.Start+offset))
				if err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				if uint64(n) != count {
					return io.ErrUnexpectedEOF
				}
				offset += count
				if decoder == nil {
					if err = emit(rawBuffer[:n]); err != nil {
						return err
					}
				} else if err = decoder.Feed(ctx, rawBuffer[:n], offset == raw.Piece.Length, decoded); err != nil {
					return err
				}
			}
			return flush()
		})
	})
}
