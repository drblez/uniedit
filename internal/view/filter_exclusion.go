package view

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

// FilterExclusionJob добавляет только совпадения среди frozen видимых строк.
// Старые manual exclusions объединяются, будущий CONTEXT не расширяет их scope.
type FilterExclusionJob struct {
	// Job задаёт source/draft/callbacks; его Core становится новой manual mask.
	Job FilterJob
	// Predicate — новое буквальное EXCLUDE условие по полной исходной строке.
	Predicate LinePredicate
	// Visible — active immutable маска до этого EXCLUDE; Previous — прежняя manual mask.
	Visible, Previous *VisibilityStore
}

// Run строит union прежних исключений и нового frozen visible совпадения.
// ctx/resume имеют контракт FilterJob.Run; входные stores той же root/revision.
// Возвращает полную новую manual mask либо checkpoint/ошибку, active view не меняется.
func (j FilterExclusionJob) Run(ctx context.Context, resume *FilterCheckpoint) (FilterJobResult, error) {
	if j.Visible == nil || j.Job.Match == nil || j.Job.Chain.Validate() != nil {
		return FilterJobResult{}, ErrFilterInvalid
	}
	chain := j.Job.Chain
	identity := j.Visible.header.identity
	if identity.FilterID != chain.ID || identity.RootID != chain.RootID || identity.Revision != chain.Revision {
		return FilterJobResult{}, ErrFilterStale
	}
	if j.Previous != nil && (j.Previous.header.identity != chain.ManualExcluded || j.Previous.header.lines != j.Visible.header.lines) {
		return FilterJobResult{}, ErrFilterStale
	}
	if j.Previous == nil && chain.ManualExcluded != (VisibilityIdentity{}) {
		return FilterJobResult{}, ErrFilterStale
	}
	match := j.Job.Match
	j.Job.Match = func(ctx context.Context, line search.PreparedLine, predicate LinePredicate) (bool, error) {
		if j.Previous != nil {
			old, err := j.Previous.Contains(ctx, line.Number)
			if err != nil || old {
				return old, err
			}
		}
		visible, err := j.Visible.Contains(ctx, line.Number)
		if err != nil || !visible {
			return false, err
		}
		return match(ctx, line, predicate)
	}
	var raw [64]byte
	identities := []VisibilityIdentity{identity, {}}
	if j.Previous != nil {
		identities[1] = j.Previous.header.identity
	}
	for index, id := range identities {
		for field, value := range []uint64{id.FilterID, id.Generation, uint64(id.RootID), uint64(id.Revision)} {
			binary.LittleEndian.PutUint64(raw[index*32+field*8:], value)
		}
	}
	j.Job.ScopeSHA = sha256.Sum256(raw[:])
	chain.Predicates = []LinePredicate{j.Predicate}
	chain.ContextN = 0
	chain.ManualExcluded = VisibilityIdentity{}
	chain.State = FilterBuilding
	chain.VisibilityGeneration = 0
	if err := chain.Validate(); err != nil {
		return FilterJobResult{}, err
	}
	j.Job.Chain = chain
	return j.Job.Run(ctx, resume)
}
