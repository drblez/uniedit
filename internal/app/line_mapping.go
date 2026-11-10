package app

import (
	"context"
	"math"
	"sort"

	"git.drblez.ru/drblez/uniedit/internal/command"
)

// lineSourceMapping хранит только численные source/output intervals одной правки.
// Metadata не содержит text/root pins и живёт до сброса filter move chain.
type lineSourceMapping struct {
	segments  []command.LineSegment
	prefix    []uint64
	originals []int
	release   func()
}

// newLineSourceMapping допускает immutable forward/inverse lookup до копирования.
func newLineSourceMapping(ctx context.Context, plan *command.LinePlan, admit command.Admission) (*lineSourceMapping, error) {
	if uint64(len(plan.Segments)) > (math.MaxUint64-4096)/256 {
		return nil, ErrInvalid
	}
	release, err := admit(ctx, uint64(len(plan.Segments))*256+4096)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, ErrInvalid
	}
	m := &lineSourceMapping{segments: append([]command.LineSegment(nil), plan.Segments...), prefix: make([]uint64, len(plan.Segments)), release: release}
	var total uint64
	for i, s := range m.segments {
		count := uint64(1)
		if !s.Blank {
			count = s.Last - s.First + 1
		}
		if s.Repeat == 0 || count > math.MaxUint64/s.Repeat || count*s.Repeat > math.MaxUint64-total {
			release()
			return nil, ErrInvalid
		}
		total += count * s.Repeat
		m.prefix[i] = total
		if s.Original {
			m.originals = append(m.originals, i)
		}
	}
	sort.Slice(m.originals, func(i, j int) bool { return m.segments[m.originals[i]].First < m.segments[m.originals[j]].First })
	return m, nil
}

// sourceOf переводит новый ordinal только в сохранённую исходную identity.
func (m *lineSourceMapping) sourceOf(line uint64) (uint64, bool) {
	if m == nil || line == 0 {
		return 0, false
	}
	i := sort.Search(len(m.prefix), func(i int) bool { return m.prefix[i] >= line })
	if i == len(m.prefix) {
		return 0, false
	}
	s := m.segments[i]
	if !s.Original || s.Blank {
		return 0, false
	}
	before := uint64(0)
	if i > 0 {
		before = m.prefix[i-1]
	}
	return s.First + (line-before-1)%(s.Last-s.First+1), true
}

// outputOf переводит старую identity в её единственную сохранённую/перенесённую запись.
func (m *lineSourceMapping) outputOf(line uint64) (uint64, bool) {
	if m == nil || line == 0 {
		return 0, false
	}
	at := sort.Search(len(m.originals), func(i int) bool { return m.segments[m.originals[i]].Last >= line })
	if at == len(m.originals) {
		return 0, false
	}
	i := m.originals[at]
	s := m.segments[i]
	if line < s.First {
		return 0, false
	}
	before := uint64(0)
	if i > 0 {
		before = m.prefix[i-1]
	}
	return before + line - s.First + 1, true
}

// close освобождает только собственный admitted metadata буфер.
func (m *lineSourceMapping) close() {
	if m != nil && m.release != nil {
		m.release()
		m.release = nil
		m.segments = nil
		m.prefix = nil
		m.originals = nil
	}
}

// sourceExcluded проверяет frozen исходные X/XX ranges без массива на все строки.
func sourceExcluded(ranges []command.LineRange, line uint64) bool {
	at := sort.Search(len(ranges), func(i int) bool { return ranges[i].Last >= line })
	return at < len(ranges) && ranges[at].First <= line
}
