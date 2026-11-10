package session

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// PreparedGeneration ещё не выбран session manifest. Даже готовый draft нельзя
// удалять до подтверждения остановки Owner; неизвестная публикация запрещает GC.
type PreparedGeneration struct {
	source       GenerationSnapshot
	manifest     GenerationManifest
	manifestHash [32]byte
	owner        RecoveryWaiter
	pages        *document.PageStore
	log          *WAL
	stats        document.CompactStats
	ready        bool
}

// Manifest возвращает копию manifest подготовленного p; активным он станет
// лишь после подтверждённой публикации session manifest.
func (p *PreparedGeneration) Manifest() GenerationManifest { return p.manifest }

// ManifestHash возвращает SHA-256 всех байтов записанного manifest p.
func (p *PreparedGeneration) ManifestHash() [32]byte { return p.manifestHash }

// Pages возвращает заимствованный metadata store нового поколения p;
// его физический owner должен оставаться живым до завершения потребителей.
func (p *PreparedGeneration) Pages() *document.PageStore { return p.pages }

// WAL возвращает заимствованный журнал подготовленного p; это ещё не
// подтверждение выбора поколения session manifest.
func (p *PreparedGeneration) WAL() *WAL { return p.log }

// Stats возвращает копию статистики переноса достижимых страниц p.
func (p *PreparedGeneration) Stats() document.CompactStats { return p.stats }

// CompactionInput задаёт отдельные пустые Destination/Marks/WAL/Manifest
// backends, возрастающую NextGeneration и WALID. Open открывает retained raw
// stores, Owner подтверждает физический Wait; Progress/VerifyProgress могут
// прервать копирование/полную hash-проверку. Файлы остаются draft до Activate.
type CompactionInput struct {
	Destination, Marks, WAL, Manifest document.PageBackend
	NextGeneration, WALID             uint64
	Open                              StoreOpener
	Owner                             RecoveryWaiter
	Progress                          func(document.CompactStats) error
	VerifyProgress                    func(StoreVerification) error
}

// pinCompaction фиксирует головы и живые pins, резервируя удержание активного физического поколения.
func (g *Generations) pinCompaction() (GenerationSnapshot, document.SnapshotLease, error) {
	if g == nil {
		return GenerationSnapshot{}, nil, document.ErrInvalid
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	epoch := g.epochs[g.active]
	if epoch.quarantined {
		return GenerationSnapshot{}, nil, ErrGenerationUncertain
	}
	if g.publishing || g.mutation != nil {
		return GenerationSnapshot{}, nil, document.ErrBusy
	}
	snapshot := GenerationSnapshot{storage: epoch.storage, documentID: g.documentID, generation: g.active, stamp: g.stamp, heads: epoch.heads}
	for _, heads := range epoch.pins {
		snapshot.retained = append(snapshot.retained, heads)
	}
	if g.nextPin == ^uint64(0) {
		return GenerationSnapshot{}, nil, document.ErrOverflow
	}
	g.nextPin++
	epoch.pins[g.nextPin] = epoch.heads
	return snapshot, &generationLease{owner: g, generation: g.active, pin: g.nextPin}, nil
}

// checkGenerationHeads сверяет root/history/catalogue/savepoint и sequence до переноса поколения.
func checkGenerationHeads(ctx context.Context, pages *document.PageStore, id document.DocumentID, heads GenerationHeads) (*document.StoreCatalogue, error) {
	if !heads.valid() {
		return nil, document.ErrInvalid
	}
	root, err := document.LoadRoot(ctx, pages, heads.Root)
	if err != nil {
		return nil, err
	}
	history, err := document.LoadHistory(ctx, pages, heads.History)
	if err != nil {
		return nil, err
	}
	state := history.Snapshot()
	if state.Root != root.Reference() || state.Revision != heads.Revision || state.DurableSeq != heads.Sequence {
		return nil, ErrWALCorrupt
	}
	if _, err = document.LoadRoot(ctx, pages, heads.SavedRoot); err != nil {
		return nil, err
	}
	catalogue, err := document.LoadStoreCatalogue(ctx, pages, heads.Catalogue)
	if err != nil {
		return nil, err
	}
	if catalogue.DocumentID() != id {
		return nil, ErrWALCorrupt
	}
	return catalogue, nil
}

// PrepareCompaction удерживает физическое поколение на всё время чтения.
// Активные edits разрешены после capture, но изменившиеся heads запретят Activate.
// В RAM остаются только головы живых pins, а граф/marks и raw bytes идут с диска.
func (g *Generations) PrepareCompaction(ctx context.Context, input CompactionInput) (result *PreparedGeneration, failure error) {
	if ctx == nil || input.Destination == nil || input.Marks == nil || input.WAL == nil || input.Manifest == nil || input.Open == nil || input.Owner == nil || input.NextGeneration == 0 || input.WALID == 0 {
		return nil, document.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snapshot, lease, err := g.pinCompaction()
	if err != nil {
		return nil, err
	}
	defer func() { failure = errors.Join(failure, lease.Release()) }()
	if input.NextGeneration <= snapshot.generation {
		return nil, document.ErrInvalid
	}
	pages, err := snapshot.storage.ReadOnlyView(ctx, 16<<10)
	if err != nil {
		return nil, err
	}
	heads := append([]GenerationHeads{snapshot.heads}, snapshot.retained...)
	catalogues := make([]*document.StoreCatalogue, 0, len(heads))
	seen := map[document.PageRef]bool{}
	for _, head := range heads {
		catalogue, err := checkGenerationHeads(ctx, pages, snapshot.documentID, head)
		if err != nil {
			return nil, err
		}
		if !seen[head.Catalogue] {
			seen[head.Catalogue] = true
			catalogues = append(catalogues, catalogue)
		}
	}
	// Один полный hash на raw store. Общие entries прежних catalogue heads
	// обнаруживаются дисковым Lookup, без RAM set размера всего документа.
	for i, catalogue := range catalogues {
		resolver := CatalogueResolver{Pages: pages, Catalogue: catalogue, Open: input.Open}
		err = catalogue.Walk(ctx, func(descriptor document.StoreDescriptor) error {
			for _, previous := range catalogues[:i] {
				old, err := previous.Lookup(ctx, descriptor.ID, descriptor.Generation)
				if errors.Is(err, document.ErrStoreNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				if old != descriptor {
					return document.ErrStale
				}
				return nil
			}
			return resolver.verifyDescriptor(ctx, descriptor, input.VerifyProgress)
		})
		if err != nil {
			return nil, err
		}
	}
	resolve := func(ctx context.Context, piece document.Piece) (document.StoreDescriptor, error) {
		for _, catalogue := range catalogues {
			descriptor, err := catalogue.ResolvePiece(ctx, piece)
			if errors.Is(err, document.ErrStoreNotFound) {
				continue
			}
			return descriptor, err
		}
		return document.StoreDescriptor{}, document.ErrStoreNotFound
	}
	seeds := func(ctx context.Context, visit func(document.RetainedPage) error) error {
		for _, head := range heads {
			for _, item := range []document.RetainedPage{{Ref: head.Root, Kind: document.RootPage}, {Ref: head.History, Kind: document.HistoryPage}, {Ref: head.Catalogue, Kind: document.CataloguePage}, {Ref: head.SavedRoot, Kind: document.RootPage}} {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := visit(item); err != nil {
					return err
				}
			}
		}
		return nil
	}
	stats, err := pages.CompactPages(ctx, input.Destination, input.Marks, seeds, resolve, input.Progress)
	if err != nil {
		return nil, err
	}
	next, err := document.OpenPageStore(ctx, input.Destination, 16<<10)
	if err != nil {
		return nil, err
	}
	for _, head := range heads {
		if _, err = checkGenerationHeads(ctx, next, snapshot.documentID, head); err != nil {
			return nil, err
		}
	}
	log, err := CreateWAL(ctx, input.WAL, WALBase{DocumentID: snapshot.documentID, Generation: input.NextGeneration, Sequence: snapshot.heads.Sequence, Revision: snapshot.heads.Revision, Root: snapshot.heads.Root, History: snapshot.heads.History}, nil)
	if err != nil {
		return nil, err
	}
	manifest := GenerationManifest{DocumentID: snapshot.documentID, Generation: input.NextGeneration, WALID: input.WALID, Heads: snapshot.heads}
	hash, err := writeGenerationManifest(ctx, input.Manifest, manifest)
	if err != nil {
		return nil, err
	}
	return &PreparedGeneration{source: snapshot, manifest: manifest, manifestHash: hash, owner: input.Owner, pages: next, log: log, stats: stats, ready: true}, nil
}
