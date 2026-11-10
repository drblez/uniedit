// Package view описывает ограниченную проекцию единственного root документа.
package view

import (
	"git.drblez.ru/drblez/uniedit/internal/document"
	"sync"
)

// ViewID — ненулевой logical ID представления, не QWidget pointer/native handle.
type ViewID uint64

// Mode определяет Browse исходника либо Edit защищённого root; право read-only
// хранит Document отдельно и не зависит от Full/Windowed отображения.
type Mode string

// Browse не имеет native edit buffer, Edit использует Full либо Windowed
// одной логической модели и общей истории.
const (
	Browse Mode = "Browse"
	Edit   Mode = "Edit"
)

// Projection описывает только native буферизацию, не область действий над root.
type Projection string

// NoNativeBuffer допустим Browse; Full отображает целый root, Windowed —
// bounded рабочее окно. Переключение не создаёт отдельную историю текста.
const (
	NoNativeBuffer Projection = "None"
	Full           Projection = "Full"
	Windowed       Projection = "Windowed"
)

// Selection содержит Active признак и логический Range одного root.
// При Active=false Range не используется; native offsets сюда не записываются.
type Selection struct {
	Active bool
	Range  document.DocRange
}

// ViewState связывает ID с DocumentID/RootID/Revision, Mode/Projection и
// логическими Cursor/Selection/Viewport. FilterID/ThemeID задают независимые
// отображения, не другой текст. Все активные позиции относятся к одному RootID.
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

// Validate проверяет ненулевые IDs/Revision, общность RootID всех позиций,
// сочетание Mode/Projection и активный Selection. Возвращает document.ErrInvalid
// либо nil; наличие реальных страниц/версии caller подтверждает до публикации.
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

// View под mu хранит state одной версии представления без текста/файлов.
// Подготовку новой проекции и перенос позиций caller выполняет до Apply.
type View struct {
	mu    sync.Mutex
	state ViewState
}

// New принимает checked state и возвращает owned View либо ошибку Validate.
// Файлов/буфера текста/истории не создаёт, state копируется в короткую модель.
func New(state ViewState) (*View, error) {
	if err := state.Validate(); err != nil {
		return nil, err
	}
	return &View{state: state}, nil
}

// Snapshot возвращает согласованную копию ViewState под mutex без I/O.
// Изменение копии не меняет v и не переносит позицию в другую revision.
func (v *View) Snapshot() ViewState { v.mu.Lock(); defer v.mu.Unlock(); return v.state }

// SwitchProjection меняет только способ показа. root/history/cursor/selection/
// viewport не зависят от того, сколько текста сейчас находится в native буфере.
// SwitchProjection принимает expected текущей ревизии и projection Full/
// Windowed либо None для Browse. Возвращает stale/invalid либо nil после
// смены способа показа; native буфер и все logical positions подготавливает caller.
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
// Apply принимает expected прежней revision и checked next с теми же ViewID/
// DocumentID. Возвращает stale/invalid либо nil атомарной смены metadata;
// next не может уменьшить revision или сменить root без её увеличения.
// Текст/история и подготовка native проекции сюда не передаются.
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
