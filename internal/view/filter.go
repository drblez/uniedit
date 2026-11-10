package view

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"unicode/utf8"
)

// ErrFilterInvalid означает неверное условие/metadata без частичного изменения.
var ErrFilterInvalid = errors.New("недопустимое условие фильтра")

// ErrFilterStale запрещает применить visibility другой исходной версии.
var ErrFilterStale = errors.New("фильтр относится к другой версии исходного текста")

// ErrHiddenRange требует раскрыть скрытые строки до изменения диапазона в P1.
var ErrHiddenRange = errors.New("диапазон включает скрытые строки; раскройте его перед изменением")

// FilterState отделяет представление All, подготовку и готовый immutable артефакт.
type FilterState string

const (
	// FilterAll — исходный полный вид после единого RESET.
	FilterAll FilterState = "All"
	// FilterBuilding сохраняет прежний показанный вид до окончания нового draft.
	FilterBuilding FilterState = "Building"
	// FilterReady допускает только VisibilityGeneration той же root/revision.
	FilterReady FilterState = "Ready"
	// FilterStale оставляет прежние условия, но запрещает их старую маску после правки.
	FilterStale FilterState = "Stale"
	// FilterFailed не публикует частичную видимость при отмене/ресурсном отказе.
	FilterFailed FilterState = "Failed"
)

// LinePredicate задаёт буквальное условие на полной исходной строке без EOL.
// Все Predicates цепочки пересекаются до применения контекста/исключений.
type LinePredicate struct {
	// Pattern — непустой корректный UTF-8 без ограничения длины продукта.
	Pattern string
	// CaseSensitive выбирает тот же режим Unicode сопоставления, что общий поиск.
	CaseSensitive bool
}

// FilterChain — принадлежащая caller metadata недеструктивного представления.
// Методы создают собственную копию Predicates и не меняют root/dirty/history.
type FilterChain struct {
	// ID уникален для цепочки; Version возрастает при изменении её условий.
	ID, Version uint64
	// RootID/Revision закрепляют полную исходную версию, не видимое окно.
	RootID   document.RootID
	Revision document.Revision
	// Predicates — пересечение ONLY по исходным строкам, не по прежнему экрану.
	Predicates []LinePredicate
	// ContextN — любое неотрицательное число соседей; не ограничивается 10000.
	ContextN uint64
	// ManualExcluded — отдельная маска исходных строк, применяемая последней.
	ManualExcluded VisibilityIdentity
	// State/VisibilityGeneration разделяют draft и готовый derived артефакт.
	State                FilterState
	VisibilityGeneration uint64
}

// NewFilterChain создаёт полный вид источника root/revision с ненулевым id.
// Возвращает отдельную metadata либо ошибку; чтение текста/создание индекса нет.
func NewFilterChain(id uint64, root document.RootID, revision document.Revision) (FilterChain, error) {
	chain := FilterChain{ID: id, Version: 1, RootID: root, Revision: revision, State: FilterAll}
	return chain, chain.Validate()
}

// Validate проверяет полную цепочку без I/O. Возвращает nil либо invalid/stale;
// неверный вход не разрешает применить старую маску или частичный результат.
func (c FilterChain) Validate() error {
	if c.ID == 0 || c.Version == 0 || c.RootID == 0 || c.Revision == 0 {
		return ErrFilterInvalid
	}
	switch c.State {
	case FilterAll, FilterBuilding, FilterReady, FilterStale, FilterFailed:
	default:
		return ErrFilterInvalid
	}
	if c.State == FilterReady && c.VisibilityGeneration == 0 {
		return ErrFilterInvalid
	}
	for _, predicate := range c.Predicates {
		if predicate.Pattern == "" || !utf8.ValidString(predicate.Pattern) {
			return ErrFilterInvalid
		}
	}
	if c.ManualExcluded != (VisibilityIdentity{}) {
		if c.ManualExcluded.FilterID != c.ID || c.ManualExcluded.Generation == 0 || c.ManualExcluded.RootID != c.RootID || c.ManualExcluded.Revision != c.Revision {
			return ErrFilterStale
		}
	}
	if c.State == FilterAll && (len(c.Predicates) > 0 || c.ContextN != 0 || c.ManualExcluded != (VisibilityIdentity{}) || c.VisibilityGeneration != 0) {
		return ErrFilterInvalid
	}
	return nil
}

// next копирует mutable metadata перед одной атомарной сменой условий.
func (c FilterChain) next() (FilterChain, error) {
	if err := c.Validate(); err != nil {
		return FilterChain{}, err
	}
	version, err := document.Add64(c.Version, 1)
	if err != nil {
		return FilterChain{}, err
	}
	c.Version = version
	c.Predicates = append([]LinePredicate(nil), c.Predicates...)
	c.State = FilterBuilding
	return c, nil
}

// Only добавляет predicate к пересечению на полном root. predicate заимствован
// по значению; возвращает новую Building цепочку/ошибку, прежняя не меняется.
func (c FilterChain) Only(predicate LinePredicate) (FilterChain, error) {
	if predicate.Pattern == "" || !utf8.ValidString(predicate.Pattern) {
		return FilterChain{}, ErrFilterInvalid
	}
	next, err := c.next()
	if err != nil {
		return FilterChain{}, err
	}
	next.Predicates = append(next.Predicates, predicate)
	return next, next.Validate()
}

// Context устанавливает neighbors без продуктового верхнего предела.
// Возвращает новый draft/ошибку; соседи добавляются после пересечения ONLY.
func (c FilterChain) Context(neighbors uint64) (FilterChain, error) {
	next, err := c.next()
	if err != nil {
		return FilterChain{}, err
	}
	next.ContextN = neighbors
	return next, next.Validate()
}

// Excluded устанавливает уже построенную manual mask excluded той же версии.
// Возвращает новый draft/ошибку; исключения не входят в пересечение/расширение
// и применяются последними. Zero identity явно очищает только ручную маску.
func (c FilterChain) Excluded(excluded VisibilityIdentity) (FilterChain, error) {
	next, err := c.next()
	if err != nil {
		return FilterChain{}, err
	}
	next.ManualExcluded = excluded
	return next, next.Validate()
}

// Reset одним действием очищает условия, контекст, исключения и visibility.
// Возвращает полный вид той же исходной версии либо ошибку; root не меняется.
func (c FilterChain) Reset() (FilterChain, error) {
	next, err := c.next()
	if err != nil {
		return FilterChain{}, err
	}
	next.Predicates = nil
	next.ContextN = 0
	next.ManualExcluded = VisibilityIdentity{}
	next.VisibilityGeneration = 0
	next.State = FilterAll
	return next, next.Validate()
}

// Publish принимает только завершённый артефакт generation текущего draft.
// Возвращает Ready metadata/ошибку; физический Sync/проверка store — обязанность owner.
func (c FilterChain) Publish(generation uint64) (FilterChain, error) {
	if err := c.Validate(); err != nil {
		return FilterChain{}, err
	}
	if c.State != FilterBuilding || generation == 0 {
		return FilterChain{}, ErrFilterInvalid
	}
	c.State = FilterReady
	c.VisibilityGeneration = generation
	return c, nil
}

// MarkStale запрещает применение маски после изменения исходного root/revision.
// Возвращает отдельную копию условий, которую caller может явно перестроить;
// старые manual line IDs не выдаются за номера новой версии.
func (c FilterChain) MarkStale() (FilterChain, error) {
	if err := c.Validate(); err != nil {
		return FilterChain{}, err
	}
	c.Predicates = append([]LinePredicate(nil), c.Predicates...)
	c.State = FilterStale
	return c, nil
}

// Fingerprint считает hash семантики цепочки для checkpoint/repeat.
// Возвращает SHA-256/ошибку без текстовых журналов; transient State и output
// generation не входят в hash, входная manual generation входит полностью.
func (c FilterChain) Fingerprint() ([32]byte, error) {
	if err := c.Validate(); err != nil {
		return [32]byte{}, err
	}
	hash := sha256.New()
	var word [8]byte
	add := func(value uint64) { binary.LittleEndian.PutUint64(word[:], value); _, _ = hash.Write(word[:]) }
	for _, value := range []uint64{c.ID, c.Version, uint64(c.RootID), uint64(c.Revision), c.ContextN, c.ManualExcluded.FilterID, c.ManualExcluded.Generation, uint64(c.ManualExcluded.RootID), uint64(c.ManualExcluded.Revision), uint64(len(c.Predicates))} {
		add(value)
	}
	for _, predicate := range c.Predicates {
		add(uint64(len(predicate.Pattern)))
		_, _ = hash.Write([]byte(predicate.Pattern))
		if predicate.CaseSensitive {
			add(1)
		} else {
			add(0)
		}
	}
	var result [32]byte
	copy(result[:], hash.Sum(nil))
	return result, nil
}

// ContextBounds возвращает включительные исходные границы вокруг line.
// total/line используют uint64 с 1, neighbors — произвольное неотрицательное N.
// При выходе за документ возвращает ошибку; сумма не переполняется даже у MaxUint64.
func ContextBounds(total, line, neighbors uint64) (uint64, uint64, error) {
	if line == 0 || line > total {
		return 0, 0, ErrFilterInvalid
	}
	return line - min(line-1, neighbors), line + min(total-line, neighbors), nil
}

// MatchLine пересекает ONLY на одной полной исходной строке, без учёта прежней
// видимости. ctx управляет отменой; test синхронно проверяет predicate на той же
// полной строке (включая scratch для длинной строки). Возвращает опорное совпадение
// либо ошибку; контекст и manual exclusions здесь намеренно ещё не применяются.
func (c FilterChain) MatchLine(ctx context.Context, test func(context.Context, LinePredicate) (bool, error)) (bool, error) {
	if err := c.Validate(); err != nil {
		return false, err
	}
	if ctx == nil || test == nil {
		return false, ErrFilterInvalid
	}
	for _, predicate := range c.Predicates {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		matched, err := test(ctx, predicate)
		if err != nil || !matched {
			return false, err
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return true, nil
}
