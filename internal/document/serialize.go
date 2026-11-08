package document

import "context"

// SerializationCodec отделяет общую структуру root от конкретных codecs/I/O.
// Body не включает BOM: это заголовок всего документа. Callback заимствует bytes
// только до возврата; пустой диапазон не означает пустой native window.
type SerializationCodec interface {
	Preamble(Format) ([]byte, error)
	WriteRange(context.Context, RawRange, Format, func([]byte) error) error
}

func (s *RootSnapshot) Serialize(ctx context.Context, codec SerializationCodec, emit func([]byte) error) error {
	if ctx == nil || codec == nil || emit == nil {
		return ErrInvalid
	}
	return s.Use(ctx, func(root *Root, state DocumentSnapshot) error { return root.Serialize(ctx, codec, emit) })
}

// Serialize пишет весь immutable root. Caller удерживает physical generation
// lease на время вызова; метод не берёт повторный RootSnapshot RLock.
func (root *Root) Serialize(ctx context.Context, codec SerializationCodec, emit func([]byte) error) error {
	if root == nil || ctx == nil || codec == nil || emit == nil {
		return ErrInvalid
	}
	format := root.Format()
	var writeError error
	write := func(data []byte) error {
		if writeError != nil {
			return writeError
		}
		if err := ctx.Err(); err != nil {
			writeError = err
			return err
		}
		if len(data) > 256<<10 {
			writeError = ErrInvalid
			return writeError
		}
		if len(data) == 0 {
			return nil
		}
		writeError = emit(data)
		return writeError
	}
	header, err := codec.Preamble(format)
	if err != nil {
		return err
	}
	if len(header) > 4 {
		return ErrInvalid
	}
	if err = write(header); err != nil {
		return err
	}
	provenance, err := NewProvenance(root)
	if err != nil {
		return err
	}
	whole, err := provenance.WholeRange(ctx)
	if err != nil {
		return err
	}
	return provenance.WalkRange(ctx, whole, func(raw RawRange) error {
		if err := codec.WriteRange(ctx, raw, format, write); err != nil {
			return err
		}
		return writeError
	})
}
