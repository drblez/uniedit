// Package view описывает ограниченную проекцию единственного root документа.
package view

import (
	"git.drblez.ru/drblez/uniedit/internal/document"
	"sync"
)

type ViewID uint64
type Mode string

const (
	Browse Mode = "Browse"
	Edit   Mode = "Edit"
)

type Projection string

const (
	NoNativeBuffer Projection = "None"
	Full           Projection = "Full"
	Windowed       Projection = "Windowed"
)

type Selection struct {
	Active bool
	Range  document.DocRange
}
type ViewState struct {
	ID                ViewID
	DocumentID        document.DocumentID
	RootID            document.RootID
	Revision          document.Revision
	Mode              Mode
	Projection        Projection
	Cursor            document.DocPosition
	Selection         Selection
	Viewport          document.DocPosition
	FilterID, ThemeID uint64
}

func (s ViewState) Validate() error {
	if s.ID == 0 || s.DocumentID == 0 || s.RootID == 0 || s.Revision == 0 || s.Cursor.Validate() != nil || s.Viewport.Validate() != nil || s.Cursor.RootID != s.RootID || s.Viewport.RootID != s.RootID {
		return document.ErrInvalid
	}
	if s.Mode != Browse && s.Mode != Edit || s.Mode == Browse && s.Projection != NoNativeBuffer || s.Mode == Edit && s.Projection != Full && s.Projection != Windowed {
		return document.ErrInvalid
	}
	if s.Selection.Active && (s.Selection.Range.Validate() != nil || s.Selection.Range.Start.RootID != s.RootID) {
		return document.ErrInvalid
	}
	return nil
}

type View struct {
	mu    sync.Mutex
	state ViewState
}

func New(state ViewState) (*View, error) {
	if err := state.Validate(); err != nil {
		return nil, err
	}
	return &View{state: state}, nil
}
func (v *View) Snapshot() ViewState { v.mu.Lock(); defer v.mu.Unlock(); return v.state }

// SwitchProjection меняет только способ показа. root/history/cursor/selection/
// viewport не зависят от того, сколько текста сейчас находится в native буфере.
func (v *View) SwitchProjection(expected document.Revision, projection Projection) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.state.Revision != expected {
		return document.ErrStale
	}
	next := v.state
	next.Projection = projection
	if err := next.Validate(); err != nil {
		return err
	}
	v.state = next
	return nil
}

// Apply принимает уже переведённые в новую ревизию логические позиции; view не
// пытается считать старые native offsets координатами нового документа.
func (v *View) Apply(expected document.Revision, next ViewState) error {
	if err := next.Validate(); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.state.Revision != expected {
		return document.ErrStale
	}
	if next.ID != v.state.ID || next.DocumentID != v.state.DocumentID || next.Revision < expected || next.Revision == expected && next.RootID != v.state.RootID {
		return document.ErrInvalid
	}
	v.state = next
	return nil
}
