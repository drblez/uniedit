package source

import (
	"context"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// FileUTF8Reader декодирует закреплённый файл последовательно без полной копии.
// SourceVersion и владение reader проверяет вызывающий до/после прохода.
type FileUTF8Reader struct {
	ctx          context.Context
	reader       ReadAtBackend
	size, offset uint64
	decoder      *Decoder
	raw          [16 << 10]byte
	decoded      [64 << 10]byte
	first, last  int
	finished     bool
	failure      error
}

// NewFileUTF8Reader создаёт reader UTF-8 без BOM над backend размера size.
// ctx отменяет чтение; format задаёт strict codec/BOM. Возвращает reader либо
// ошибку параметров/codec; рабочие 80 КиБ caller допускает до вызова.
func NewFileUTF8Reader(ctx context.Context, reader ReadAtBackend, size uint64, format document.Format) (*FileUTF8Reader, error) {
	if ctx == nil || reader == nil || format.Validate() != nil {
		return nil, document.ErrInvalid
	}
	decoder, err := NewDecoder(format.Encoding, format.BOM)
	if err != nil {
		return nil, err
	}
	return &FileUTF8Reader{ctx: ctx, reader: reader, size: size, decoder: decoder}, nil
}

// Read копирует очередные UTF-8 bytes в data. Возвращает count/EOF либо terminal
// ошибку codec/I/O/отмены; raw чтение не превышает 16 КиБ за один вызов backend.
func (r *FileUTF8Reader) Read(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	for r.first == r.last {
		if r.failure != nil {
			return 0, r.failure
		}
		if r.finished {
			return 0, io.EOF
		}
		count := min(uint64(len(r.raw)), r.size-r.offset)
		if count > 0 {
			n, err := r.reader.ReadAt(r.ctx, r.raw[:count], int64(r.offset))
			if err != nil && !errors.Is(err, io.EOF) {
				r.failure = err
				return 0, err
			}
			if uint64(n) != count {
				r.failure = io.ErrUnexpectedEOF
				return 0, r.failure
			}
		}
		r.offset += count
		r.finished = r.offset == r.size
		r.first = 0
		r.last = 0
		if err := r.decoder.Feed(r.ctx, r.raw[:count], r.finished, func(value DecodedRune) error {
			// Длина и байты берутся из проекции: недопустимая единица выдаётся
			// своими байтами, а не U+FFFD.
			n := value.Len()
			if n <= 0 || r.last > len(r.decoded)-n {
				return document.ErrOverflow
			}
			r.last = len(value.AppendUTF8(r.decoded[:r.last]))
			return nil
		}); err != nil {
			r.failure = err
			return 0, err
		}
	}
	n := copy(data, r.decoded[r.first:r.last])
	r.first += n
	return n, nil
}
