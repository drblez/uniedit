package session

import (
	"context"
	"errors"
	"math"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
	"git.drblez.ru/drblez/uniedit/internal/document"
)

// generationError сохраняет обезличенный стек panic при неизвестной активации поколения.
type generationError struct{ trace diagnostics.Trace }

// Error возвращает безопасный текст неопределённой публикации без путей и содержимого.
func (e generationError) Error() string { return ErrGenerationUncertain.Error() }

// Is сравнивает target с ErrGenerationUncertain и возвращает результат для errors.Is.
func (e generationError) Is(target error) bool { return target == ErrGenerationUncertain }

// DiagnosticCode возвращает фиксированную безопасную категорию PanicFailure.
func (e generationError) DiagnosticCode() string { return "PanicFailure" }

// DiagnosticTrace возвращает сохранённый обезличенный стек panic, без текста документа.
func (e generationError) DiagnosticTrace() diagnostics.Trace { return e.trace }

// ErrGenerationUncertain — публикация поколения требует обследования.
var ErrGenerationUncertain = errors.New("публикация поколения требует обследования")

// GenerationHeads связывает Root/History/Catalogue/SavedRoot одного
// поколения с логической Revision и подтверждённой WAL Sequence.
type GenerationHeads struct {
	Root, History, Catalogue, SavedRoot document.PageRef
	Revision                            document.Revision
	Sequence                            uint64
}

// valid проверяет ненулевые защищённые refs и монотонные счётчики головы.
func (h GenerationHeads) valid() bool {
	return validRef(h.Root) && validRef(h.History) && validRef(h.Catalogue) && validRef(h.SavedRoot) && h.Revision != 0 && h.Sequence != 0
}

// GenerationSnapshot — копия heads и внутренних storage/generation/stamp
// для проверки конкурирующих изменений. retained содержит только головы живых
// pins; Capture не заменяет отдельное физическое удержание файлов.
type GenerationSnapshot struct {
	storage           *document.PageStore
	documentID        document.DocumentID
	generation, stamp uint64
	heads             GenerationHeads
	retained          []GenerationHeads
}

// DocumentID возвращает идентичность документа снимка s.
func (s GenerationSnapshot) DocumentID() document.DocumentID { return s.documentID }

// Generation возвращает номер физического поколения снимка s.
func (s GenerationSnapshot) Generation() uint64 { return s.generation }

// Heads возвращает копию защищённых голов снимка s; pin не продлевается.
func (s GenerationSnapshot) Heads() GenerationHeads { return s.heads }

// generationEpoch хранит физический store, owner, головы живых pins и запреты GC/публикации.
type generationEpoch struct {
	storage                          *document.PageStore
	id                               uint64
	heads                            GenerationHeads
	owner                            RecoveryWaiter
	pins                             map[uint64]GenerationHeads
	retired, collecting, quarantined bool
}

// Generations относится к одному документу. Actor берёт BeginMutation до WAL
// и завершает Complete после публикации Document/History: compaction не может
// вклиниться между физическим Commit и обновлением heads. Mutex не держится на I/O.
type Generations struct {
	mu                                    sync.Mutex
	documentID                            document.DocumentID
	active, maxGeneration, stamp, nextPin uint64
	epochs                                map[uint64]*generationEpoch
	mutation                              *GenerationMutation
	publishing                            bool
}

// GenerationMutation резервирует generation/stamp владельца от BeginMutation
// до Complete/Abort; finished запрещает повторное завершение токена.
type GenerationMutation struct {
	owner             *Generations
	generation, stamp uint64
	finished          bool
}

// generationLease удерживает конкретный pin поколения до однократного Release.
type generationLease struct {
	owner           *Generations
	generation, pin uint64
	released        bool
}

// NewGenerations создаёт управление поколениями documentID, начиная с
// generation и heads в storage. owner обязан подтверждать физический Wait.
// Возвращает Generations либо ErrInvalid для нулевых/неполных аргументов;
// само наличие refs не заменяет проверку дисковых страниц.
func NewGenerations(documentID document.DocumentID, generation uint64, heads GenerationHeads, storage *document.PageStore, owner RecoveryWaiter) (*Generations, error) {
	if documentID == 0 || generation == 0 || !heads.valid() || storage == nil || owner == nil {
		return nil, document.ErrInvalid
	}
	epoch := &generationEpoch{storage: storage, id: generation, heads: heads, owner: owner, pins: map[uint64]GenerationHeads{}}
	return &Generations{documentID: documentID, active: generation, maxGeneration: generation, stamp: 1, epochs: map[uint64]*generationEpoch{generation: epoch}}, nil
}

// Capture возвращает копию текущих голов g для последующей сверки.
// Возвращает ErrInvalid для nil или ErrGenerationUncertain при quarantine;
// физический pin этим методом не захватывается.
func (g *Generations) Capture() (GenerationSnapshot, error) {
	if g == nil {
		return GenerationSnapshot{}, document.ErrInvalid
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	epoch := g.epochs[g.active]
	if epoch.quarantined {
		return GenerationSnapshot{}, ErrGenerationUncertain
	}
	snapshot := GenerationSnapshot{storage: epoch.storage, documentID: g.documentID, generation: g.active, stamp: g.stamp, heads: epoch.heads}
	for _, heads := range epoch.pins {
		snapshot.retained = append(snapshot.retained, heads)
	}
	return snapshot, nil
}

// matches сравнивает storage, идентичность, поколение, stamp и все головы под mutex владельца.
func (g *Generations) matches(s GenerationSnapshot) bool {
	return s.storage == g.epochs[g.active].storage && s.documentID == g.documentID && s.generation == g.active && s.stamp == g.stamp && s.heads == g.epochs[g.active].heads
}

// BeginMutation резервирует g для изменения от expected. Возвращает
// одноразовый токен либо ErrInvalid/ErrGenerationUncertain/ErrBusy/ErrStale.
// Токен нужно Complete после публикации либо Abort до подтверждённого Commit.
func (g *Generations) BeginMutation(expected GenerationSnapshot) (*GenerationMutation, error) {
	if g == nil {
		return nil, document.ErrInvalid
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.epochs[g.active].quarantined {
		return nil, ErrGenerationUncertain
	}
	if g.publishing || g.mutation != nil {
		return nil, document.ErrBusy
	}
	if !g.matches(expected) {
		return nil, document.ErrStale
	}
	token := &GenerationMutation{owner: g, generation: g.active, stamp: g.stamp}
	g.mutation = token
	return token, nil
}

// Complete завершает m новыми heads без регресса revision/sequence.
// Возвращает ошибку аргументов, устаревшего токена или переполнения stamp;
// после успеха освобождает резервацию и увеличивает stamp владельца.
func (m *GenerationMutation) Complete(heads GenerationHeads) error {
	if m == nil || m.owner == nil || !heads.valid() {
		return document.ErrInvalid
	}
	g := m.owner
	g.mu.Lock()
	defer g.mu.Unlock()
	if m.finished || g.mutation != m || g.active != m.generation || g.stamp != m.stamp {
		return document.ErrStale
	}
	before := g.epochs[g.active].heads
	if heads.Revision < before.Revision || heads.Sequence < before.Sequence || heads.Revision == before.Revision && (heads.Root != before.Root || heads.History != before.History || heads.Catalogue != before.Catalogue) {
		return document.ErrInvalid
	}
	if g.stamp == math.MaxUint64 {
		return document.ErrOverflow
	}
	g.epochs[g.active].heads = heads
	g.stamp++
	g.mutation = nil
	m.finished = true
	return nil
}

// Abort допустим только до подтверждённого Commit. Uncertain блокирует новую
// публикацию после потерянного ответа; не снимается поздним сообщением об успехе.
func (m *GenerationMutation) Abort(uncertain bool) error {
	if m == nil || m.owner == nil {
		return document.ErrInvalid
	}
	g := m.owner
	g.mu.Lock()
	defer g.mu.Unlock()
	if m.finished || g.mutation != m {
		return document.ErrStale
	}
	if uncertain {
		g.epochs[g.active].quarantined = true
	}
	g.mutation = nil
	m.finished = true
	return nil
}

// PinSnapshot удерживает refs активного g под ctx. Возвращает lease
// с обязанностью Release либо ошибку отмены/аргументов, Busy, Stale, quarantine
// или переполнения pin ID; refs должны точно соответствовать текущим головам.
func (g *Generations) PinSnapshot(ctx context.Context, refs document.SnapshotReferences) (document.SnapshotLease, error) {
	if g == nil || ctx == nil {
		return nil, document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	epoch := g.epochs[g.active]
	if epoch.quarantined {
		return nil, ErrGenerationUncertain
	}
	if g.publishing || g.mutation != nil {
		return nil, document.ErrBusy
	}
	if refs.Storage != epoch.storage || refs.DocumentID != g.documentID || refs.Root != epoch.heads.Root || refs.History != epoch.heads.History {
		return nil, document.ErrStale
	}
	if g.nextPin == math.MaxUint64 {
		return nil, document.ErrOverflow
	}
	g.nextPin++
	epoch.pins[g.nextPin] = epoch.heads
	return &generationLease{owner: g, generation: g.active, pin: g.nextPin}, nil
}

// Release снимает pin l под mutex owner; повторный вызов даёт nil.
// Возвращает ErrInvalid/ErrStale для неверного lease, файлы не удаляет.
func (l *generationLease) Release() error {
	if l == nil || l.owner == nil {
		return document.ErrInvalid
	}
	g := l.owner
	g.mu.Lock()
	defer g.mu.Unlock()
	if l.released {
		return nil
	}
	epoch := g.epochs[l.generation]
	if epoch == nil {
		return document.ErrStale
	}
	delete(epoch.pins, l.pin)
	l.released = true
	return nil
}

// GenerationActivation выражает физически подтверждённый исход публикации
// нового поколения; отсутствие подтверждения не считается отказом до публикации.
type GenerationActivation uint8

// Исходы активации: GenerationActivationUnknown — требуется обследование,
// GenerationNotActivated — точно не выбран, GenerationActivatedDurably —
// новый session manifest устойчиво подтверждён.
const (
	GenerationActivationUnknown GenerationActivation = iota
	GenerationNotActivated
	GenerationActivatedDurably
)

// GenerationActivator публикует подготовленное поколение под ctx.
// Возвращает физический исход и ошибку; только ActivatedDurably разрешает
// переключение и последующий GC, Unknown удерживает оба поколения.
type GenerationActivator func(context.Context, *PreparedGeneration) (GenerationActivation, error)

// Activate вызывает publisher durable session manifest вне mutex. Только явный
// ActivatedDurably разрешает смену active. При неизвестном исходе оба поколения
// остаются quarantined, без автоматического выбора/повтора/удаления.
func (g *Generations) Activate(ctx context.Context, candidate *PreparedGeneration, publish GenerationActivator) (failure error) {
	if g == nil || ctx == nil || candidate == nil || publish == nil || !candidate.ready {
		return document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	if g.epochs[g.active].quarantined {
		g.mu.Unlock()
		return ErrGenerationUncertain
	}
	if g.publishing || g.mutation != nil {
		g.mu.Unlock()
		return document.ErrBusy
	}
	if !g.matches(candidate.source) {
		g.mu.Unlock()
		return document.ErrStale
	}
	if candidate.manifest.Generation <= g.maxGeneration || candidate.manifest.DocumentID != g.documentID || g.stamp == math.MaxUint64 {
		g.mu.Unlock()
		return document.ErrInvalid
	}
	g.publishing = true
	g.maxGeneration = candidate.manifest.Generation
	old := g.epochs[g.active]
	next := &generationEpoch{storage: candidate.pages, id: candidate.manifest.Generation, heads: candidate.manifest.Heads, owner: candidate.owner, pins: map[uint64]GenerationHeads{}, retired: true}
	g.epochs[next.id] = next
	g.mu.Unlock()
	outcome := GenerationActivationUnknown
	defer func() {
		value := recover()
		g.mu.Lock()
		defer g.mu.Unlock()
		g.publishing = false
		if value != nil {
			failure = generationError{trace: diagnostics.CaptureTrace(2)}
		}
		if outcome == GenerationActivatedDurably && failure == nil && value == nil {
			old.retired = true
			next.retired = false
			g.active = next.id
			g.stamp++
			return
		}
		if outcome != GenerationNotActivated || value != nil {
			old.quarantined = true
			next.quarantined = true
			failure = errors.Join(ErrGenerationUncertain, failure)
		}
	}()
	outcome, failure = publish(ctx, candidate)
	if outcome == GenerationNotActivated && failure == nil {
		failure = document.ErrInvalid
	}
	return failure
}

// Collect удаляет только metadata/WAL/manifest старого поколения, никогда raw
// base/add по одному generation ID: их сохраняет новый catalogue. Caller также
// удерживает отдельные rollback pins до разрешённой очистки совместимой версии.
// Owner.Wait доказывает закрытие всех I/O refs поколения либо выход их процессов.
func (g *Generations) Collect(ctx context.Context, generation uint64, remove func(context.Context, document.DocumentID, uint64) error) (failure error) {
	if g == nil || ctx == nil || remove == nil {
		return document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	epoch := g.epochs[generation]
	if epoch == nil {
		g.mu.Unlock()
		return document.ErrStale
	}
	if epoch.quarantined {
		g.mu.Unlock()
		return ErrGenerationUncertain
	}
	if generation == g.active || !epoch.retired || epoch.collecting || len(epoch.pins) != 0 {
		g.mu.Unlock()
		return document.ErrBusy
	}
	epoch.collecting = true
	g.mu.Unlock()
	defer func() {
		if recover() != nil {
			g.mu.Lock()
			epoch.collecting = false
			epoch.quarantined = true
			g.mu.Unlock()
			failure = generationError{trace: diagnostics.CaptureTrace(2)}
		}
	}()
	if err := epoch.owner.Wait(ctx); err != nil {
		g.mu.Lock()
		epoch.collecting = false
		g.mu.Unlock()
		return err
	}
	err := ctx.Err()
	if err == nil {
		err = remove(ctx, g.documentID, generation)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	epoch.collecting = false
	if err != nil {
		epoch.quarantined = true
		return err
	}
	delete(g.epochs, generation)
	return nil
}
