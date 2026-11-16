//go:build windows

package platform

import (
	"context"
	"errors"
)

type windowsSaveGate struct {
	next          uint64
	live          map[uint64]bool
	before, after CallKind
	publications  int
}

var errWindowsSaveInjected = errors.New("контролируемый отказ I/O")

func (g *windowsSaveGate) AcquireFile(ctx context.Context) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	g.next++
	if g.live == nil {
		g.live = map[uint64]bool{}
	}
	g.live[g.next] = true
	return g.next, nil
}
func (g *windowsSaveGate) ReleaseFile(id uint64) { delete(g.live, id) }
func (g *windowsSaveGate) Do(ctx context.Context, call IOCall, action func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if call.Kind == g.before {
		return errWindowsSaveInjected
	}
	if call.Publishing {
		g.publications++
	}
	err := action()
	if err == nil && call.Kind == g.after {
		return errWindowsSaveInjected
	}
	return err
}
