package source

import (
	"git.drblez.ru/drblez/uniedit/internal/document"
	"sync"
)

type AnchorOrigin struct {
	RootID        document.RootID
	SourceVersion SourceVersion
}

func (o AnchorOrigin) validate() error {
	if o.SourceVersion.Generation != 0 {
		if o.RootID != 0 {
			return ErrInvalidSource
		}
		return o.SourceVersion.Validate()
	}
	if o.RootID == 0 || o.SourceVersion != (SourceVersion{}) {
		return ErrInvalidSource
	}
	return nil
}
func (o AnchorOrigin) equal(other AnchorOrigin) bool {
	return o.RootID == other.RootID && (o.SourceVersion.Generation == 0 && other.SourceVersion.Generation == 0 || o.SourceVersion.ObservedEqual(other.SourceVersion))
}

type SparseAnchor struct {
	Origin                     AnchorOrigin
	RawOffset                  uint64
	UTF8Offset, CompletedLines document.Count
	CurrentLineStart           uint64
	Decoder                    DecoderState
	Lines                      LineState
	PendingCR                  bool
}

func (a SparseAnchor) Validate() error {
	if a.Origin.SourceVersion.Generation != 0 && a.Decoder.Piece {
		return ErrInvalidSource
	}
	if a.Origin.validate() != nil || a.UTF8Offset.Validate() != nil || a.CompletedLines.Validate() != nil || a.Decoder.InputOffset != a.RawOffset || a.Decoder.UTF8Offset != a.UTF8Offset || a.Lines.LineStart != a.CurrentLineStart || a.Lines.PendingCR != a.PendingCR || a.Lines.NextRaw > a.RawOffset {
		return ErrInvalidSource
	}
	if _, err := RestoreDecoder(a.Decoder); err != nil {
		return err
	}
	if _, err := RestoreLineCounter(a.Lines); err != nil {
		return err
	}
	if a.CompletedLines.Known {
		line, err := document.Add64(a.CompletedLines.Value, 1)
		if err != nil || line != a.Lines.Line {
			return ErrInvalidSource
		}
	}
	return nil
}

type anchorEntry struct {
	anchor   SparseAnchor
	sequence uint64
}

// SparseIndex — ограниченный удаляемый кэш опор из уже нужного чтения.
// Вытеснение не влияет на документ: отсутствие опоры означает обычный проход.
// Полное дисковое построение/Ready и фоновая политика добавляются отдельно.
type SparseIndex struct {
	mu       sync.Mutex
	origin   AnchorOrigin
	entries  []anchorEntry
	capacity int
	sequence uint64
}

func NewSparseIndex(origin AnchorOrigin, cacheBytes uint64) (*SparseIndex, error) {
	if origin.validate() != nil || cacheBytes < 512 || cacheBytes > 2<<20 {
		return nil, ErrInvalidSource
	}
	capacity := int(cacheBytes / 512)
	return &SparseIndex{origin: origin, capacity: capacity, entries: make([]anchorEntry, 0, capacity)}, nil
}
func (index *SparseIndex) Add(anchor SparseAnchor) error {
	if err := anchor.Validate(); err != nil {
		return err
	}
	if !index.origin.equal(anchor.Origin) {
		return ErrStaleSource
	}
	index.mu.Lock()
	defer index.mu.Unlock()
	// Переполнение служебного LRU не делает координаты ложными: кэш пересоздаётся.
	next, err := document.Add64(index.sequence, 1)
	if err != nil {
		index.entries = index.entries[:0]
		index.sequence = 0
		next = 1
	}
	index.sequence = next
	oldest := 0
	for i, entry := range index.entries {
		if entry.anchor.RawOffset == anchor.RawOffset {
			index.entries[i] = anchorEntry{anchor, next}
			return nil
		}
		if entry.sequence < index.entries[oldest].sequence {
			oldest = i
		}
	}
	entry := anchorEntry{anchor, next}
	if len(index.entries) < index.capacity {
		index.entries = append(index.entries, entry)
	} else {
		index.entries[oldest] = entry
	}
	return nil
}
func (index *SparseIndex) Before(origin AnchorOrigin, offset uint64) (SparseAnchor, bool, error) {
	if origin.validate() != nil {
		return SparseAnchor{}, false, ErrInvalidSource
	}
	if !index.origin.equal(origin) {
		return SparseAnchor{}, false, ErrStaleSource
	}
	index.mu.Lock()
	defer index.mu.Unlock()
	found := -1
	for i, entry := range index.entries {
		if entry.anchor.RawOffset <= offset && (found < 0 || entry.anchor.RawOffset > index.entries[found].anchor.RawOffset) {
			found = i
		}
	}
	if found < 0 {
		return SparseAnchor{}, false, nil
	}
	return index.entries[found].anchor, true, nil
}
func (index *SparseIndex) CacheBytes() uint64 {
	index.mu.Lock()
	defer index.mu.Unlock()
	return uint64(cap(index.entries)) * 512
}
