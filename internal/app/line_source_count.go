package app

import (
	"context"
	"errors"
	"io"
	"math"
)

// sourceLogicalLines считает CR/LF/CRLF одним потоком без индекса/массива строк.
func (o *desktopOwner) sourceLogicalLines(ctx context.Context, r *desktopRecord) (uint64, error) {
	lines := uint64(1)
	pending := false
	advance := func() error {
		if lines == math.MaxUint64 {
			return ErrInvalid
		}
		lines++
		return nil
	}
	err := o.withStructuredInput(ctx, r, func(input io.Reader) error {
		var data [64 << 10]byte
		for {
			n, err := input.Read(data[:])
			for _, b := range data[:n] {
				if pending {
					pending = false
					if e := advance(); e != nil {
						return e
					}
					if b == '\n' {
						continue
					}
				}
				if b == '\r' {
					pending = true
				} else if b == '\n' {
					if e := advance(); e != nil {
						return e
					}
				}
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			if err = ctx.Err(); err != nil {
				return err
			}
		}
		if pending {
			return advance()
		}
		return nil
	})
	return lines, err
}
