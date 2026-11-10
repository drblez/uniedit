package view

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"io"
)

// CopyStream повторно читает закреплённый логический диапазон порциями UTF-8.
// ctx отменяет I/O, emit синхронно заимствует chunk до возврата; ошибка прекращает
// проход. Реализация не должна менять selection/root и обязана проверить версию.
type CopyStream func(context.Context, func([]byte) error) error

// MeasureCopy считает весь UTF-8 диапазон без накопления текста и без size cutoff.
// ctx и stream заимствуются до возврата. Результат — полный размер либо ошибка;
// диапазон с недопустимыми байтами проекции даёт source.ErrInvalidEncoding.
// Для admission clipboard caller отдельно оценивает UTF-16/native peak.
func MeasureCopy(ctx context.Context, stream CopyStream) (uint64, error) {
	if ctx == nil || stream == nil {
		return 0, document.ErrInvalid
	}
	var length uint64
	// Порции проекции режутся по размеру, а не по символам, и могут содержать
	// недопустимые байты: корректность проверяется потоково, незавершённый
	// символ переносится в следующую порцию, неполный конец — отказ.
	var validator source.UTF8Validator
	err := stream(ctx, func(data []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validator.Feed(data, false); err != nil {
			return err
		}
		var err error
		length, err = document.Add64(length, uint64(len(data)))
		return err
	})
	if err == nil {
		err = validator.Feed(nil, true)
	}
	if err != nil {
		return 0, err
	}
	return length, nil
}

// StreamSourceSelection читает полный SourceRoot DocRange независимо от текущих
// фрагментов и окна. ctx управляет чтением; nav закрепляет fd/version/codec;
// span содержит raw границы, emit заимствует ≤64 КиБ целых единиц проекции до
// возврата. Возвращает ошибку Unicode/I/O/Cancel; публикация clipboard остаётся caller-у.
func StreamSourceSelection(ctx context.Context, nav *FileNavigator, span document.DocRange, emit func([]byte) error) error {
	if emit == nil || span.Validate() != nil {
		return document.ErrInvalid
	}
	bom, _, err := nav.validPosition(ctx, span.Start)
	if err != nil {
		return err
	}
	if _, _, err = nav.validPosition(ctx, span.End); err != nil {
		return err
	}
	for _, point := range []document.DocPosition{span.Start, span.End} {
		aligned, e := nav.Align(ctx, point.Offset, true)
		if e != nil {
			return e
		}
		if aligned != point {
			return document.ErrInvalid
		}
	}
	decoder, err := source.NewPieceDecoder(nav.Format.Encoding, bom+span.Start.Offset)
	if err != nil {
		return err
	}
	raw := make([]byte, 64<<10)
	text := make([]byte, 0, 64<<10)
	flush := func() error {
		if len(text) == 0 {
			return nil
		}
		if err := emit(text); err != nil {
			return err
		}
		text = text[:0]
		return nil
	}
	// Выдаётся проекция: недопустимая единица — своими байтами, а не U+FFFD;
	// отказ копирования по ним принимает MeasureCopy.
	decoded := func(value source.DecodedRune) error {
		count := value.Len()
		if len(text)+count > cap(text) {
			if err := flush(); err != nil {
				return err
			}
		}
		text = value.AppendUTF8(text)
		return nil
	}
	for offset := span.Start.Offset; offset < span.End.Offset; {
		if err = ctx.Err(); err != nil {
			return err
		}
		count := min(uint64(len(raw)), span.End.Offset-offset)
		n, e := nav.Reader.ReadAt(ctx, raw[:count], int64(bom+offset))
		if e != nil && !errors.Is(e, io.EOF) {
			return e
		}
		if uint64(n) != count {
			return source.ErrStaleSource
		}
		offset += count
		if err = decoder.Feed(ctx, raw[:n], offset == span.End.Offset, decoded); err != nil {
			return err
		}
	}
	return flush()
}
