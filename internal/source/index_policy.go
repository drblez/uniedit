package source

import (
	"sort"
	"sync"
	"time"
)

// IndexPolicyState объясняет разрешение фонового чтения без привязки к документу.
type IndexPolicyState struct {
	// Allowed разрешает только необязательный фон; нужное чтение не запрещается.
	Allowed bool
	// Reason — Unmeasured, Foreground, Regression либо Measured.
	Reason string
	// Pairs — число реальных A/B пар; MedianRatio относится к последним пяти.
	Pairs       uint64
	MedianRatio float64
}

// IndexPolicy хранит bounded rolling paired median и aggregate foreground флаг.
// Отсутствие профиля консервативно отключает фон, но не пополнение уже нужным чтением.
type IndexPolicy struct {
	mu         sync.Mutex
	ratios     [5]float64
	pairs      uint64
	foreground bool
}

// NewIndexPolicy возвращает политику Unmeasured без запуска измерения/таймера.
// Разрешение появится только после пяти действительных RecordPair.
func NewIndexPolicy() *IndexPolicy { return &IndexPolicy{} }

// RecordPair принимает фактические длительности no-index/with-index одного
// контрольного сценария. Возвращает ошибку для неположительных/переполненных
// счётчиков; фиксирует ratio до вычисления медианы, источник/код не сканируется.
func (p *IndexPolicy) RecordPair(without, with time.Duration) error {
	if p == nil || without <= 0 || with <= 0 {
		return ErrInvalidSource
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pairs == ^uint64(0) {
		return ErrNaturalLimit
	}
	p.ratios[p.pairs%uint64(len(p.ratios))] = float64(with) / float64(without)
	p.pairs++
	return nil
}

// SetForeground устанавливает aggregate busy состояние владельца UI/поиска.
// busy=true немедленно запрещает следующую порцию фонового чтения; ожидания нет.
func (p *IndexPolicy) SetForeground(busy bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.foreground = busy
	p.mu.Unlock()
}

// Snapshot возвращает численное решение без I/O. Медиана >1.05 отключает фон;
// foreground всегда приоритетнее даже ранее успешного профиля.
func (p *IndexPolicy) Snapshot() IndexPolicyState {
	if p == nil {
		return IndexPolicyState{Reason: "Unmeasured"}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	state := IndexPolicyState{Pairs: p.pairs, Reason: "Unmeasured"}
	if p.pairs >= uint64(len(p.ratios)) {
		ratios := p.ratios
		sort.Float64s(ratios[:])
		state.MedianRatio = ratios[len(ratios)/2]
		state.Allowed = state.MedianRatio <= 1.05
		state.Reason = "Measured"
		if !state.Allowed {
			state.Reason = "Regression"
		}
	}
	if p.foreground {
		state.Allowed = false
		state.Reason = "Foreground"
	}
	return state
}
