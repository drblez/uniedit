package app

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopStyleJob — immutable snapshot задания, не ссылка на изменяемый desktopRecord.
// pin удерживает root/raw stores до завершения всех I/O owners; binding отвергает
// поздние стили после смены root, окна или закрытия native handle.
// browseStyleSource содержит только immutable source metadata задания.
type browseStyleSource struct {
	path     string
	snapshot highlight.BrowseSnapshot
}

// closePin освобождает только существующий Edit pin; SourceRoot не владеет WAL.
func (j *desktopStyleJob) closePin() error {
	if j == nil || j.pin == nil {
		return nil
	}
	return j.pin.Close()
}

// desktopStyleJob удерживает frozen root/pin/допуски и binding одного derived
// style pass; source используется только SourceRoot, cached hit не запускает lexer заново.
type desktopStyleJob struct {
	// source задан только для SourceRoot; source file открывает style worker owner.
	source *browseStyleSource
	// cacheHit отражает повтор того же verified LexKey без нового прохода root/лексера.
	cacheHit bool
	// filtered/segments сопоставляют native bytes с непоследовательными root spans.
	filtered              bool
	segments              []desktopStyleSegment
	binding               qt.Request
	pin                   *document.RootSnapshot
	root, catalogue       document.PageRef
	metadata              platform.ObjectName
	length                uint64
	start                 document.DocPosition
	full                  bool
	language              highlight.Language
	operation, generation uint64
}

// desktopStyleResult содержит безопасные метаданные исхода без текста/пути.
type desktopStyleResult struct {
	status  qt.StylingStatus
	kind    string
	binding qt.Request
}

// desktopStyles владеет единственной горутиной подсветки и одним pending snapshot.
// Вся файловая работа идёт через Bulk/Viewport; State/WAL не отменяется ради цвета.
type desktopStyles struct {
	// runLex — backend controlled вызова; nil в options выбирает production Pool.
	runLex                func(context.Context, *worker.Pool, uint64, highlight.BaselineRequest, [32]byte, [5]*worker.RemoteFile) (highlight.BaselineReply, error)
	pool                  *worker.Pool
	client                *qt.Client
	governor              *worker.MemoryGovernor
	statePath             string
	wake                  chan struct{}
	pending               *desktopStyleJob
	closing               map[uint64]bool
	cached                map[uint64]desktopStyleCache
	results               chan desktopStyleResult
	done                  chan error
	cancel                context.CancelFunc
	mu                    sync.Mutex
	disabled              map[uint64]bool
	operation, generation atomic.Uint64
	held                  []*document.RootSnapshot
}

// newDesktopStyles создаёт coordinator с values parent; владелец явно останавливает
// его после critical State checkpoint, независимо от отмены transport.
func newDesktopStyles(parent context.Context, o *desktopOwner, results chan desktopStyleResult) *desktopStyles {
	// Срок coordinator завершается явным drain после durable checkpoint State.
	// Отмена transport не должна обрывать cache RPC до сохранения recovery roots.
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	s := &desktopStyles{pool: o.pool, client: o.client, governor: o.governor, statePath: o.options.StatePath, wake: make(chan struct{}, 1), closing: map[uint64]bool{}, cached: map[uint64]desktopStyleCache{}, results: results, done: make(chan error, 1), cancel: cancel, disabled: map[uint64]bool{}}
	s.runLex = o.options.StyleRunner
	if s.runLex == nil {
		s.runLex = func(ctx context.Context, pool *worker.Pool, id uint64, request highlight.BaselineRequest, digest [32]byte, files [5]*worker.RemoteFile) (highlight.BaselineReply, error) {
			return pool.RunLexBaseline(ctx, id, request, digest, files)
		}
	}
	s.operation.Store(uint64(1) << 62)
	s.generation.Store(o.namespace ^ (uint64(1) << 63))
	go func() {
		s.done <- Guard(0, Highlight, func() error {
			defer func() {
				s.mu.Lock()
				pending := s.pending
				s.pending = nil
				s.mu.Unlock()
				if pending != nil {
					_ = pending.closePin()
				}
				cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				s.collectClosed(worker.WithOperationID(cleanup, s.operation.Add(1)), true)
			}()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-s.wake:
				}
				s.collectClosed(worker.WithOperationID(ctx, s.operation.Add(1)), false)
				s.mu.Lock()
				job := s.pending
				s.pending = nil
				closed := job != nil && (s.closing[job.binding.DocumentID] || s.disabled[job.binding.DocumentID])
				s.mu.Unlock()
				if job == nil {
					continue
				}
				if closed {
					_ = job.closePin()
					continue
				}
				err := s.run(worker.WithOperationID(ctx, job.operation), job)
				kind := "Styled"
				status := qt.StyleReady
				if job.cacheHit {
					kind = "StyledCached"
				}
				if err != nil {
					if errors.Is(err, context.Canceled) && ctx.Err() != nil {
						return nil
					}
					if qt.IsStatus(err, qt.StaleRevision) || qt.IsStatus(err, qt.StaleHandle) || qt.IsStatus(err, qt.Busy) || errors.Is(err, errStyleClosed) || errors.Is(err, worker.ErrBulkYield) {
						kind = "StyleSuperseded"
						if errors.Is(err, worker.ErrBulkYield) {
							status = qt.StyleNone
						}
					} else {
						kind = "StyleDisabled"
						status = qt.StyleFailure
						s.mu.Lock()
						s.disabled[job.binding.DocumentID] = true
						s.mu.Unlock()
						message := "Подсветка отключена: ошибка лексера или служебного кэша. Текст и история доступны."
						if errors.Is(err, worker.ErrNoMemory) || errors.Is(err, worker.ErrStaleMemory) {
							status = qt.StyleMemory
							message = "Подсветка отключена: недостаточно подтверждённой памяти. Текст и история доступны."
						}
						if errors.Is(err, platform.ErrDiskSpace) {
							status = qt.StyleStorage
							message = "Подсветка отключена: недостаточно места для производного кэша. Текст и история доступны."
						}
						if errors.Is(err, context.DeadlineExceeded) {
							status = qt.StyleSlow
							message = "Подсветка отключена: лексер не уложился в срок. Текст и история доступны."
						}
						notice, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
						_, _ = s.client.Call(notice, qt.Request{Kind: qt.NoticeCommand}, []byte(message))
						cancel()
					}
				}
				select {
				case s.results <- desktopStyleResult{status: status, kind: kind, binding: job.binding}:
				case <-ctx.Done():
					return nil
				}
			}
		})
	}()

	return s
}

// stylePalettePayload кодирует одну общую Go тему без зависимого от языка lexer API.
func stylePalettePayload() []byte {
	data := make([]byte, 13*8)
	theme := highlight.DefaultTheme()
	for i := 0; i < 13; i++ {
		appearance, _ := theme.Appearance(highlight.Role(i))
		binary.LittleEndian.PutUint32(data[i*8:], appearance.Foreground)
		if appearance.Bold {
			data[i*8+4] |= 1
		}
		if appearance.Italic {
			data[i*8+4] |= 2
		}
		if appearance.Underline {
			data[i*8+4] |= 4
		}
	}
	return data
}

// scheduleStyling очищает прежние роли и ставит latest snapshot без очереди на символ.
func (o *desktopOwner) scheduleStyling(ctx context.Context, r *desktopRecord, retry bool) error {
	if o.styles == nil {
		return nil
	}
	language := highlight.Plain
	path := r.source.Source.Path
	if r.editor != nil {
		path = r.editor.SourcePath
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json", ".jsonl":
		language = highlight.JSON
	case ".xml", ".xsd", ".xhtml":
		language = highlight.XML
	}
	if language == highlight.Plain && !r.styleUsed {
		return nil
	}
	previousStatus := r.styleStatus
	r.styleUsed = language != highlight.Plain
	if language == highlight.Plain {
		r.styleStatus = qt.StyleNone
	} else {
		r.styleStatus = qt.StylePending
	}
	// Сброс при изменении root не оставляет цвет прежней revision. Невозможность
	// сбросить busy/stale вид не изменяет authoritative root и не отменяет правку.
	binding := o.request(r, qt.StylePaletteCommand)
	if _, err := o.client.Call(ctx, binding, stylePalettePayload()); err != nil {
		return err
	}
	if language == highlight.Plain {
		return nil
	}
	s := o.styles
	s.mu.Lock()
	disabled := s.disabled[binding.DocumentID]
	if retry {
		delete(s.disabled, binding.DocumentID)
		disabled = false
	}
	s.mu.Unlock()
	if disabled {
		r.styleStatus = previousStatus
		if r.styleStatus < qt.StyleMemory {
			r.styleStatus = qt.StyleFailure
		}
		return nil
	}
	var job *desktopStyleJob
	if r.editor == nil {
		if r.page == nil {
			return highlight.ErrInvalid
		}
		start := r.source.View.Snapshot().Viewport
		if len(r.page.Fragments) > 0 {
			start = r.page.Fragments[0].Range.Start
		}
		job = &desktopStyleJob{binding: binding, source: &browseStyleSource{path: r.source.Source.CanonicalPath, snapshot: highlight.BrowseSnapshot{Version: r.source.Source.Version, Format: r.source.Document.Snapshot().Format, ReadableBytes: r.source.ReadableBytes}}, length: r.page.WindowMap.Length, start: start, language: language, operation: s.operation.Add(1), generation: s.generation.Add(1)}
	} else {
		e := r.editor
		pin, err := document.FreezeRoot(ctx, e.Document, e.Root, e.History, e.Generations)
		if err != nil {
			return err
		}
		length := uint64(0)
		start := document.DocPosition{}
		if r.full {
			length, err = e.UTF8Length(ctx)
		} else {
			length = r.page.WindowMap.Length
			start, err = r.page.Position(0, document.Revision(r.revision), r.generation)
		}
		if err != nil {
			_ = pin.Close()
			return err
		}
		job = &desktopStyleJob{binding: binding, pin: pin, root: e.Root.Reference(), catalogue: e.Catalogue.Reference(), metadata: platform.ObjectName{Kind: platform.RootObject, ID: uint64(e.Document.Snapshot().ID), Generation: e.Generation}, length: length, start: start, full: r.full, language: language, operation: s.operation.Add(1), generation: s.generation.Add(1)}
	}
	if r.filter != nil {
		job.filtered = true
		for _, fragment := range r.page.Fragments {
			if !fragment.Synthetic {
				job.segments = append(job.segments, desktopStyleSegment{span: fragment.Range, bytes: uint64(len(fragment.Text))})
			}
		}
	}
	if job.operation == math.MaxUint64 || job.generation == math.MaxUint64 {
		_ = job.closePin()
		return document.ErrOverflow
	}
	s.mu.Lock()
	old := s.pending
	s.pending = job
	s.mu.Unlock()
	if old != nil {
		_ = old.closePin()
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

// styleVerifier сверяет размер и SHA готовых immutable артефактов потоково.
type styleVerifier struct{ files map[uint64]*worker.RemoteFile }

// Verify не доверяет одному manifest: reread доказывает bytes/hash каждого файла.
func (v styleVerifier) Verify(ctx context.Context, ref highlight.ArtifactRef) error {
	file := v.files[ref.ID]
	if file == nil {
		return highlight.ErrInvalid
	}
	size, err := file.Size(ctx)
	if err != nil {
		return err
	}
	if size != ref.Bytes {
		return highlight.ErrInvalid
	}
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	for offset := uint64(0); offset < size; {
		n := min(uint64(len(buffer)), size-offset)
		if err = styleRead(ctx, file, buffer[:n], offset); err != nil {
			return err
		}
		_, _ = hash.Write(buffer[:n])
		offset += n
	}
	var sum [32]byte
	copy(sum[:], hash.Sum(nil))
	if sum != ref.SHA256 {
		return highlight.ErrInvalid
	}
	return nil
}

// styleRead проверяет полный bounded ReadAt без превращения усечения в успех.
func styleRead(ctx context.Context, file *worker.RemoteFile, data []byte, offset uint64) error {
	n, err := file.ReadAt(ctx, data, int64(offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n != len(data) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// run создаёт cache UTF-8 из pin root через отдельные readonly Viewport capabilities.
// Новый стиль не пишет State metadata и не запускает lexer внутри GUI.
func (s *desktopStyles) run(ctx context.Context, job *desktopStyleJob) (failure error) {
	releaseBulk, err := s.pool.AcquireBulk(ctx, false)
	if err != nil {
		return errors.Join(err, job.closePin())
	}
	defer releaseBulk()
	var files []*worker.RemoteFile
	var directories []*worker.RemoteDirectory
	var bulk *worker.RemoteDirectory
	var ready *desktopStyleCache
	created := 0
	// Только подтверждённый Close разрешает unlink производных объектов.
	// Неизвестный результат удерживает pin до общего Pool.Wait и обследования.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		var closeErr error
		for i := len(files) - 1; i >= 0; i-- {
			closeErr = errors.Join(closeErr, files[i].Close(cleanup))
		}
		if closeErr == nil && bulk != nil && ctx.Err() == nil {
			if ready != nil {
				previous, exists := s.cached[job.binding.DocumentID]
				s.cached[job.binding.DocumentID] = *ready
				if exists && previous.generation != ready.generation {
					closeErr = errors.Join(closeErr, removeStyleCache(cleanup, bulk, previous.generation, 5))
				}
			} else if created > 0 {
				closeErr = errors.Join(closeErr, removeStyleCache(cleanup, bulk, job.generation, created))
			}
		}
		for i := len(directories) - 1; i >= 0; i-- {
			closeErr = errors.Join(closeErr, directories[i].Close(cleanup))
		}
		if closeErr != nil {
			if job.pin != nil {
				s.held = append(s.held, job.pin)
			}
		} else {
			closeErr = job.closePin()
		}
		failure = errors.Join(failure, closeErr)
	}()
	// Memory использует общий State процесс: отмена цвета не отменяет его RPC.
	memoryCtx, memoryCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer memoryCancel()
	ticket, err := s.pool.RequestMemory(memoryCtx, job.operation)
	if err != nil {
		return err
	}
	measured, err := awaitDesktopMeasurement(memoryCtx, ticket.Future)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = s.governor.AcceptMeasurement(measured, time.Now()); err != nil {
		return err
	}
	peak := job.length
	if job.source != nil {
		peak, err = job.source.snapshot.UTF8Upper()
		if err != nil {
			return err
		}
	}
	if peak > math.MaxUint64/48 {
		return worker.ErrNoMemory
	}
	lease, err := s.governor.Reserve(ctx, worker.BulkRole, worker.Editing, worker.PeakEstimate{Known: true, NativeStyles: peak, Layout: 48 * peak, GoBuffers: 2 << 20, Queues: 1 << 20, OtherWorkers: 1 << 20}, time.Now())
	if err != nil {
		return err
	}
	defer lease.Release()
	var root *document.Root
	var resolver source.PieceResolver
	var provenance *document.Provenance
	var whole document.DocRange
	var key highlight.LexKey
	var sourceFile *worker.RemoteFile
	var sourceNav *view.FileNavigator
	var stored, upper uint64
	var stream func(context.Context, func([]byte) error) error
	if job.source != nil {
		snapshot := job.source.snapshot
		sourceFile, err = s.pool.OpenSource(ctx, worker.ViewportRole, job.source.path, []worker.ResourceKey{{VolumeID: snapshot.Version.Identity.VolumeID, Generation: snapshot.Version.Generation, Known: true}})
		if sourceFile != nil {
			files = append(files, sourceFile)
		}
		if err != nil {
			return err
		}
		metadata, err := sourceFile.SourceMetadata(ctx)
		if err != nil {
			return err
		}
		expected := source.FileSource{Version: snapshot.Version}
		if !observedSource(expected, metadata) {
			return source.ErrStaleSource
		}
		stored = snapshot.Version.Size - uint64Preamble(snapshot.Format)
		upper, err = snapshot.UTF8Upper()
		if err != nil {
			return err
		}
		sourceNav = &view.FileNavigator{Reader: sourceFile, Version: snapshot.Version, Format: snapshot.Format, RootID: job.start.RootID}
		span := document.DocRange{Start: document.DocPosition{RootID: job.start.RootID, PieceID: 1}, End: document.DocPosition{RootID: job.start.RootID, PieceID: 1, Offset: stored}}
		stream = func(ctx context.Context, emit func([]byte) error) error {
			if err := view.StreamSourceSelection(ctx, sourceNav, span, emit); err != nil {
				return err
			}
			actual, err := sourceFile.SourceMetadata(ctx)
			if err != nil {
				return err
			}
			if !observedSource(expected, actual) {
				return source.ErrStaleSource
			}
			return nil
		}
		key, err = highlight.SourceKey(snapshot.Version, job.language)
		if err != nil {
			return err
		}
	} else {
		resources := []worker.ResourceKey{{Generation: job.metadata.Generation}}
		viewport, err := s.pool.OpenRootForRole(ctx, worker.ViewportRole, s.statePath, resources)
		if viewport != nil {
			directories = append(directories, viewport)
		}
		if err != nil {
			return err
		}
		metadata, err := viewport.Object(job.metadata, false)
		if err != nil {
			return err
		}
		pages, err := document.OpenPageStore(ctx, metadata, 256<<10)
		if err != nil {
			return err
		}
		root, err = document.LoadRoot(ctx, pages, job.root)
		if err != nil {
			return err
		}
		catalogue, err := document.LoadStoreCatalogue(ctx, pages, job.catalogue)
		if err != nil {
			return err
		}
		resolver = session.CatalogueResolver{Pages: pages, Catalogue: catalogue, Open: func(ctx context.Context, d document.StoreDescriptor) (session.StoreFile, error) {
			return openRemoteStore(ctx, viewport, d)
		}}
		key, err = highlight.RootKey(root.ID(), document.Revision(job.binding.ExpectedRevision), job.language)
		if err != nil {
			return err
		}
		provenance, err = document.NewProvenance(root)
		if err != nil {
			return err
		}
		whole, err = provenance.WholeRange(ctx)
		if err != nil {
			return err
		}
		stored = root.Stats().StoredBytes
		upper = root.Stats().UTF8Bytes.Value
		if !root.Stats().UTF8Bytes.Known {
			if stored > math.MaxUint64/4 {
				return platform.ErrDiskSpace
			}
			upper = stored * 4
		}
		stream = func(ctx context.Context, emit func([]byte) error) error {
			return source.ReadRootUTF8(ctx, provenance, whole, resolver, emit)
		}
	}
	previous, reuse := s.cached[job.binding.DocumentID]
	reuse = reuse && previous.key == key
	if job.source != nil {
		reuse = reuse && previous.sourceFormat == job.source.snapshot.Format
	}
	cacheGeneration := job.generation
	if reuse {
		cacheGeneration = previous.generation
		job.cacheHit = true
	}
	bulk, err = s.pool.OpenRootForRole(ctx, worker.BulkRole, s.statePath, []worker.ResourceKey{{Generation: cacheGeneration}})
	if bulk != nil {
		directories = append(directories, bulk)
	}
	if err != nil {
		return err
	}
	var streams [5]*worker.RemoteFile
	length := previous.length
	if reuse {
		for i := 0; i < 5; i++ {
			streams[i], err = bulk.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: uint64(i + 1), Generation: cacheGeneration}, platform.ReadOnly)
			if streams[i] != nil {
				files = append(files, streams[i])
			}
			if err != nil {
				return err
			}
		}
	} else {
		if upper > math.MaxUint64/19 {
			return platform.ErrDiskSpace
		}
		space, err := bulk.Space(ctx)
		if err != nil {
			return err
		}
		// Худшая оценка source+styles+line offsets+states+folds не расходует
		// последний запас recovery/WAL; это admission кэша, не квота документа.
		reserve := max(uint64(64<<20), stored)
		if reserve > space.AvailableBytes || 19*upper > space.AvailableBytes-reserve {
			return platform.ErrDiskSpace
		}
		sourceName := platform.ObjectName{Kind: platform.CacheObject, ID: 1, Generation: cacheGeneration}
		cache, err := bulk.OpenObject(ctx, sourceName, platform.CreateNew)
		if cache != nil {
			files = append(files, cache)
		}
		if err != nil {
			return err
		}
		created = 1
		hash := sha256.New()
		length = 0
		if err = stream(ctx, func(data []byte) error {
			if s.pool.BulkRequested() {
				return worker.ErrBulkYield
			}
			s.mu.Lock()
			closed := s.closing[job.binding.DocumentID]
			s.mu.Unlock()
			if closed {
				return errStyleClosed
			}
			n, err := cache.WriteAt(ctx, data, int64(length))
			if err != nil {
				return err
			}
			if n != len(data) {
				return io.ErrShortWrite
			}
			length += uint64(n)
			_, _ = hash.Write(data)
			return nil
		}); err != nil {
			return err
		}
		if err = cache.Sync(ctx); err != nil {
			return err
		}
		if err = cache.Close(ctx); err != nil {
			return err
		}
		streams[0], err = bulk.OpenObject(ctx, sourceName, platform.ReadOnly)
		if streams[0] != nil {
			files = append(files, streams[0])
		}
		if err != nil {
			return err
		}
		for i := 1; i < 5; i++ {
			streams[i], err = bulk.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: uint64(i + 1), Generation: cacheGeneration}, platform.CreateNew)
			if streams[i] != nil {
				files = append(files, streams[i])
			}
			if err != nil {
				return err
			}
			created++
		}
		var digest [32]byte
		copy(digest[:], hash.Sum(nil))
		request := highlight.BaselineRequest{OperationID: job.operation, GenerationID: cacheGeneration, Key: key, SourceBytes: length, PageBytes: 64 << 10, CacheBytes: 1 << 20}
		if s.pool.BulkRequested() {
			return worker.ErrBulkYield
		}
		lexCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		reply, err := s.runLex(lexCtx, s.pool, job.binding.DocumentID, request, digest, streams)
		cancel()
		if err != nil {
			return err
		}
		generation, err := highlight.NewGeneration(cacheGeneration, key)
		if err != nil {
			return err
		}
		verified, err := highlight.VerifyManifest(ctx, reply.Manifest, styleVerifier{files: map[uint64]*worker.RemoteFile{2: streams[1], 4: streams[3], 5: streams[4]}})
		if err != nil {
			return err
		}
		if err = bulk.SyncCache(ctx); err != nil {
			return err
		}
		if err = generation.Publish(verified); err != nil {
			return err
		}
		if _, err = generation.ReadyFor(key); err != nil {
			return err
		}
		ready = &desktopStyleCache{key: key, generation: cacheGeneration, length: length}
		if job.source != nil {
			ready.sourceFormat = job.source.snapshot.Format
		}
	}
	if job.filtered {
		begin := document.DocPosition{RootID: job.start.RootID, PieceID: 1}
		stream := func(span document.DocRange, emit func([]byte) error) error {
			return view.StreamSourceSelection(ctx, sourceNav, span, emit)
		}
		utf8Raw := job.source != nil && job.source.snapshot.Format.Encoding == document.UTF8
		if job.source == nil {
			begin = whole.Start
			stream = func(span document.DocRange, emit func([]byte) error) error {
				return source.ReadRootUTF8(ctx, provenance, span, resolver, emit)
			}
			utf8Raw = true
			if err = root.Walk(ctx, func(p document.Piece) error { utf8Raw = utf8Raw && p.Encoding == document.UTF8; return nil }); err != nil {
				return err
			}
		}
		return s.applyFilteredStyles(ctx, job, streams[1], length, begin, utf8Raw, root, stream)
	}
	start := uint64(0)
	if !job.full {
		if job.source != nil {
			if job.source.snapshot.Format.Encoding == document.UTF8 {
				start = job.start.Offset
			} else {
				span := document.DocRange{Start: document.DocPosition{RootID: job.start.RootID, PieceID: 1}, End: job.start}
				err = view.StreamSourceSelection(ctx, sourceNav, span, func(data []byte) error { start += uint64(len(data)); return nil })
			}
		} else if root.Format().Encoding == document.UTF8 {
			start, err = root.StoredOffsetOf(ctx, job.start)
		} else {
			err = source.ReadRootUTF8(ctx, provenance, document.DocRange{Start: whole.Start, End: job.start}, resolver, func(data []byte) error { start += uint64(len(data)); return nil })
		}
		if err != nil {
			return err
		}
	}
	if start > length || job.length > length-start {
		return document.ErrStale
	}
	roles := make([]byte, 64<<10)
	for offset := uint64(0); offset < job.length; {
		count := min(uint64(len(roles)), job.length-offset)
		if err = styleRead(ctx, streams[1], roles[:count], start+offset); err != nil {
			return err
		}
		for i := range roles[:count] {
			roles[i] = byte(highlight.RoleOf(job.language, roles[i]))
		}
		req := job.binding
		req.Kind = qt.StyleRolesCommand
		req.Arg0 = offset
		if _, err = s.client.Call(ctx, req, roles[:count]); err != nil {
			return err
		}
		offset += count
	}
	if job.source != nil {
		return nil
	}
	return s.applyFolds(ctx, job, streams, start, length)
}

// applyFolds переводит глобальный line index baseline в локальные строки окна.
func (s *desktopStyles) applyFolds(ctx context.Context, job *desktopStyleJob, files [5]*worker.RemoteFile, start, length uint64) error {
	size, err := files[2].Size(ctx)
	if err != nil {
		return err
	}
	if size%8 != 0 || size < 16 {
		return highlight.ErrInvalid
	}
	lines := size/8 - 1
	// LineStart(i) монотонен. Ищем содержащую старт строку за O(log L) без RAM индекса.
	lo, hi := uint64(0), lines
	var word [8]byte
	for lo+1 < hi {
		mid := lo + (hi-lo)/2
		if err = styleRead(ctx, files[2], word[:], mid*8); err != nil {
			return err
		}
		if binary.LittleEndian.Uint64(word[:]) <= start {
			lo = mid
		} else {
			hi = mid
		}
	}
	first := lo
	end := start + job.length
	lo, hi = first, lines
	for lo+1 < hi {
		mid := lo + (hi-lo)/2
		if err = styleRead(ctx, files[2], word[:], mid*8); err != nil {
			return err
		}
		if binary.LittleEndian.Uint64(word[:]) <= end {
			lo = mid
		} else {
			hi = mid
		}
	}
	last := lo
	buffer := make([]byte, 64<<10)
	for line := first; line <= last; {
		count := min(uint64(len(buffer)/4), last-line+1)
		if err = styleRead(ctx, files[4], buffer[:count*4], line*4); err != nil {
			return err
		}
		req := job.binding
		req.Kind = qt.StyleFoldsCommand
		req.Arg0 = line - first
		if _, err = s.client.Call(ctx, req, buffer[:count*4]); err != nil {
			return err
		}
		line += count
	}
	return nil
}

// releaseHeld освобождает pins только после успешного общего Pool.Wait.
func (s *desktopStyles) releaseHeld() error {
	var failure error
	for _, pin := range s.held {
		failure = errors.Join(failure, pin.Close())
	}
	s.held = nil
	return failure
}

// tryStyling локализует отказ производной подсветки: известный Commit текста
// не становится ошибкой редактирования из-за цвета. Повтор возможен явно из меню.
func (o *desktopOwner) tryStyling(ctx context.Context, r *desktopRecord, retry bool) {
	if err := o.scheduleStyling(ctx, r, retry); err != nil && !errors.Is(err, context.Canceled) && !qt.IsStatus(err, qt.Busy) && !qt.IsStatus(err, qt.StaleRevision) {
		if o.styles != nil {
			o.styles.mu.Lock()
			o.styles.disabled[uint64(r.source.Document.Snapshot().ID)] = true
			o.styles.mu.Unlock()
		}
		notice, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_, _ = o.client.Call(notice, qt.Request{Kind: qt.NoticeCommand}, []byte("Подсветка отключена: производный кэш недоступен. Текст и история сохранены."))
	}
}

// errStyleClosed прекращает подготовку производного кэша между порциями без Kill State.
var errStyleClosed = errors.New("документ подсветки закрыт")

// desktopStyleCache выбирается только после VerifyManifest/Sync/Close, не по mtime.
type desktopStyleCache struct {
	// sourceFormat различает декодирование одного FileSource под разными codec.
	sourceFormat       document.Format
	key                highlight.LexKey
	generation, length uint64
}

// removeStyleCache удаляет ровно известные собственные производные файлы generation.
func removeStyleCache(ctx context.Context, dir *worker.RemoteDirectory, generation uint64, count int) error {
	for i := 1; i <= count; i++ {
		if err := dir.RemoveCache(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: uint64(i), Generation: generation}); err != nil {
			return err
		}
	}
	return nil
}

// forget снимает pending snapshot и ставит GC кэша закрытой вкладки без ожидания I/O.
func (s *desktopStyles) forget(id uint64) {
	s.mu.Lock()
	s.closing[id] = true
	var old *desktopStyleJob
	if s.pending != nil && s.pending.binding.DocumentID == id {
		old = s.pending
		s.pending = nil
	}
	delete(s.disabled, id)
	s.mu.Unlock()
	if old != nil {
		_ = old.closePin()
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// collectClosed выполняет только GC verified кэшей, не recovery или root stores.
// Неизвестный/зависший владелец оставляет файлы для обследования вместо unlink.
func (s *desktopStyles) collectClosed(ctx context.Context, all bool) {
	s.mu.Lock()
	ids := make([]uint64, 0, len(s.closing))
	for id := range s.closing {
		if _, exists := s.cached[id]; exists {
			ids = append(ids, id)
		} else {
			delete(s.closing, id)
		}
	}
	s.mu.Unlock()
	if all {
		ids = ids[:0]
		for id := range s.cached {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	// GC начинается только для существующего кэша и завершается независимо от
	// логической отмены. Реальный deadline/I/O отказ по-прежнему сохраняет участников.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	ctx = cleanup
	dir, err := s.pool.OpenRootForRole(ctx, worker.BulkRole, s.statePath, []worker.ResourceKey{{Generation: 1}})
	if dir == nil {
		return
	}
	defer dir.Close(ctx)
	if err != nil {
		return
	}
	for _, id := range ids {
		if entry, exists := s.cached[id]; exists {
			if err = removeStyleCache(ctx, dir, entry.generation, 5); err != nil {
				return
			}
			delete(s.cached, id)
		}
		s.mu.Lock()
		delete(s.closing, id)
		s.mu.Unlock()
	}
}

// desktopStyleStatus — внутреннее задание обновления статуса конкретной вкладки.
const desktopStyleStatus uint64 = 1<<63 | 2
