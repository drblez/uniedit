package app

import (
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
	"strings"
)

// desktopFollowTick — низкоприоритетная порция без самостоятельной goroutine.
const desktopFollowTick uint64 = 1<<63 | 3

// remoteFollow сохраняет один descriptor и независимо инспектирует текущее имя.
type remoteFollow struct {
	file *worker.RemoteFile
	pool *worker.Pool
	path string
}

// ReadAt читает только закреплённый fd в Viewport worker.
func (i remoteFollow) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	return i.file.ReadAt(ctx, data, offset)
}

// Descriptor возвращает текущую metadata того же fd, даже после rename.
func (i remoteFollow) Descriptor(ctx context.Context) (source.Metadata, error) {
	return i.file.SourceMetadata(ctx)
}

// Path различает безопасный NotFound и отказ чтения/прав доступа.
func (i remoteFollow) Path(ctx context.Context) (source.Metadata, bool, error) {
	m, err := (worker.RemoteInspector{Pool: i.pool, Role: worker.ViewportRole, Resources: []worker.ResourceKey{{Generation: 1}}}).Inspect(ctx, i.path)
	var remote *worker.RemoteError
	if errors.As(err, &remote) && remote.Code == "NotFound" {
		return source.Metadata{}, false, nil
	}
	return m, err == nil, err
}

// browseMetadata отправляет только безопасный статус и флаги, без текста файла.
func (o *desktopOwner) browseMetadata(ctx context.Context, r *desktopRecord) error {
	req := o.request(r, qt.BrowseStateCommand)
	if r.follow != nil && r.follow.Snapshot().Enabled {
		req.Arg0 |= 1
	}
	if r.autoScroll {
		req.Arg0 |= 2
	}
	status := r.followStatus
	if r.indexStatus != "" {
		status = strings.TrimSpace(status + " " + r.indexStatus)
	}
	_, err := o.client.Call(ctx, req, []byte(status))
	return err
}

// stopFollow закрывает fd в отдельном cleanup ctx, сохраняя предупреждение EOF.
func (o *desktopOwner) stopFollow(ctx context.Context, r *desktopRecord) error {
	if r.follow != nil {
		state := r.follow.Stop()
		r.followStatus = "Наблюдение выключено"
		if state.PendingLine {
			r.followStatus += "; последняя строка не завершена"
		}
	}
	return o.closeFollowFile(ctx, r)
}

// closeFollowFile подтверждает Close без изменения decoder/state будущего Bind.
func (o *desktopOwner) closeFollowFile(ctx context.Context, r *desktopRecord) error {
	if r.followFile != nil {
		cleanup, cancel := worker.Detached(ctx)
		defer cancel()
		if err := r.followFile.Close(cleanup); err != nil {
			return err
		}
		r.followFile = nil
	}
	return nil
}

// browseAction управляет Follow и автопрокруткой независимо; Edit готовит базу
// только после явного действия пользователя, без условия готовности индекса.
func (o *desktopOwner) browseAction(ctx context.Context, r *desktopRecord, job desktopJob) (DesktopEvent, error) {
	event := DesktopEvent{Kind: "Action", DocumentID: r.source.Document.Snapshot().ID, Mode: document.Browse}
	if r.editor != nil || r.pendingProjection {
		return event, document.ErrReadOnly
	}
	switch job.action {
	case qt.BuildIndexAction:
		if err := o.stopIndex(ctx, r); err != nil {
			return event, err
		}
		r.indexRequested = true
		r.indexManual = true
		r.indexNext = nil
		r.indexStatus = "Индекс: подготовка"
		o.indexActive.Store(true)
	case qt.AutoScrollAction:
		switch job.arg {
		case 0:
			r.autoScroll = !r.autoScroll
		case 1:
			r.autoScroll = true
		case 2:
			r.autoScroll = false
		default:
			return event, document.ErrInvalid
		}
		if r.autoScroll {
			if err := o.browseEnd(ctx, r); err != nil {
				r.autoScroll = false
				return event, err
			}
		}
	case qt.PrepareEditAction:
		if err := o.stopIndex(ctx, r); err != nil {
			return event, err
		}
		if err := o.stopFollow(ctx, r); err != nil {
			return event, err
		}
		// Неполная единица в конце файла не препятствует Edit: база строится по
		// всему файлу, а декодер выдаёт такой конец в проекции недопустимыми байтами.
		if err := o.prepareRecord(ctx, r); err != nil {
			return event, err
		}
		event.Mode = r.editor.Document.Snapshot().Mode
		return event, nil
	case qt.FollowAction:
		if err := o.stopIndex(ctx, r); err != nil {
			return event, err
		}
		if r.follow != nil && r.follow.Snapshot().Enabled {
			if err := o.stopFollow(ctx, r); err != nil {
				return event, err
			}
			break
		}
		file, err := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
		if file != nil {
			r.followFile = file
		}
		if err != nil {
			return event, err
		}
		metadata, err := file.SourceMetadata(ctx)
		if err != nil {
			return event, err
		}
		if observedBrowseSource(r.source.Source, metadata) {
			r.follow, err = source.NewFollowTail(ctx, file, r.source.Source.Version, r.source.Document.Snapshot().Format)
		} else {
			// Даже после rotation/truncate Follow должен включаться. Первый Poll
			// обнаружит новое поколение до чтения bytes и выполнит штатный rebind.
			r.follow, err = source.NewFollow(r.source.Source.Version, r.source.Document.Snapshot().Format)
		}
		if err != nil {
			_ = o.stopFollow(ctx, r)
			return event, err
		}
		r.followStatus = "Наблюдение включено"
	default:
		return event, document.ErrInvalid
	}
	return event, o.browseMetadata(ctx, r)
}

// uint64Preamble возвращает уже проверенную длину BOM без повторного I/O.
func uint64Preamble(format document.Format) uint64 {
	data, _ := source.Preamble(format)
	return uint64(len(data))
}

// publishFollowVersion привязывает новый immutable SourceRoot; append сохраняет
// raw позиции, truncate/replace сбрасывает их, не смешивая поколения источника.
func (o *desktopOwner) publishFollowVersion(ctx context.Context, r *desktopRecord, state source.FollowUpdate, reset bool) error {
	if err := o.capture(ctx, r, nil); err != nil {
		return err
	}
	id, err := o.index.AllocateID()
	if err != nil {
		return err
	}
	old := r.source.Document.Snapshot()
	nextRoot := document.RootID(id)
	if err = r.source.Document.ObserveSource(old.Revision, nextRoot); err != nil {
		return err
	}
	next := r.source.Document.Snapshot()
	if reset {
		r.followResetRevision = uint64(next.Revision)
	}
	v := r.source.View.Snapshot()
	// ObserveTail проверяет завершённость у EOF без прохода всего backlog.
	// Неполный scalar остаётся за видимой границей до его дописывания.
	visible := min(state.Offset, state.Current.Size) - uint64Preamble(next.Format) - uint64(state.PendingBytes)
	rebind := func(p document.DocPosition) document.DocPosition {
		p.RootID = nextRoot
		p.Offset = min(p.Offset, visible)
		if reset {
			p.Offset = 0
		}
		return p
	}
	v.RootID, v.Revision = nextRoot, next.Revision
	v.Cursor = rebind(v.Cursor)
	v.Viewport = rebind(v.Viewport)
	if reset {
		v.Selection = view.Selection{}
	} else if v.Selection.Active {
		v.Selection.Range.Start = rebind(v.Selection.Range.Start)
		v.Selection.Range.End = rebind(v.Selection.Range.End)
	}
	if r.autoScroll && !v.Selection.Active {
		v.Cursor = document.DocPosition{RootID: nextRoot, PieceID: 1, Offset: visible}
	}
	if err = r.source.View.Apply(old.Revision, v); err != nil {
		return err
	}
	r.source.Source.Version = state.Current
	r.source.ReadableBytes = document.Count{Known: true, Value: visible}
	r.navigationIndex = nil
	if err = o.index.RebindSource(next.ID, r.source.Source); err != nil {
		return err
	}
	r.root, r.revision = nextRoot, uint64(next.Revision)
	job := desktopJob{view: r.handle, action: qt.SeekAction}
	job.position = &v.Viewport
	if r.autoScroll {
		point := v.Viewport
		point.Offset = visible
		job.position = &point
	}
	if err = o.browsePage(ctx, r, r.followFile, job); err != nil {
		return err
	}
	return o.tabMetadata(ctx, r)
}

// browseEnd немедленно показывает принятый EOF при включении автопрокрутки;
// запись/Follow не требуются для самого перехода. Descriptor принадлежит helper
// только когда он открыт здесь, а логический view откатывается до публикации.
func (o *desktopOwner) browseEnd(ctx context.Context, r *desktopRecord) (failure error) {
	file := r.followFile
	if file == nil {
		var err error
		file, err = o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
		if file != nil {
			defer func() { failure = errors.Join(failure, o.closeSource(ctx, file)) }()
		}
		if err != nil {
			return err
		}
	}
	previous := r.source.View.Snapshot()
	size := r.source.Source.Version.Size - uint64Preamble(r.source.Document.Snapshot().Format)
	if r.source.ReadableBytes.Known {
		size = r.source.ReadableBytes.Value
	}
	end := document.DocPosition{RootID: r.root, PieceID: 1, Offset: size}
	next := previous
	next.Viewport = end
	if !next.Selection.Active {
		next.Cursor = end
	}
	if err := r.source.View.Apply(next.Revision, next); err != nil {
		return err
	}
	published := false
	defer func() {
		if failure != nil && !published {
			_ = r.source.View.Apply(previous.Revision, previous)
		}
	}()
	if err := o.browsePage(ctx, r, file, desktopJob{view: r.handle, action: qt.SeekAction, position: &end}); err != nil {
		return err
	}
	published = true
	return nil
}

// followTick читает ≤64 КиБ и ≤12 bytes хвоста на документ, без полного backlog.
// ReadFailed/Missing оставляют прежний показанный кадр и явный статус.
func (o *desktopOwner) followTick(ctx context.Context) error {
	for _, r := range o.records {
		if r.follow == nil || !r.follow.Snapshot().Enabled || r.followFile == nil {
			continue
		}
		update, err := r.follow.ObserveTail(ctx, remoteFollow{r.followFile, o.pool, r.source.Source.CanonicalPath})
		r.followStatus = followStatusText(update.Kind)
		if err != nil {
			r.followStatus = "Ошибка наблюдения; показан прежний кадр"
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if e := o.browseMetadata(ctx, r); e != nil {
				return e
			}
			continue
		}
		if update.NeedsRebind {
			// Old fd is physically closed before new path becomes authoritative.
			if err = o.closeFollowFile(ctx, r); err != nil {
				return err
			}
			file, e := o.pool.OpenSource(ctx, worker.ViewportRole, r.source.Source.CanonicalPath, []worker.ResourceKey{{Generation: 1}})
			if file != nil {
				r.followFile = file
			}
			if e != nil {
				return e
			}
			m, e := file.SourceMetadata(ctx)
			if e != nil {
				return e
			}
			version := source.SourceVersion{Generation: update.Next.Generation, Identity: m.Identity, Size: m.Size, Modified: m.Modified, HasFullHash: m.HasFullHash, FullHash: m.FullHash}
			if e = r.follow.Bind(version, r.source.Document.Snapshot().Format); e != nil {
				return e
			}
			r.follow, e = source.NewFollowTail(ctx, file, version, r.source.Document.Snapshot().Format)
			if e != nil {
				return e
			}
			next := r.follow.Snapshot()
			r.followStatus = followStatusText(update.Kind) + "; новое поколение"
			if e = o.publishFollowVersion(ctx, r, next, true); e != nil {
				return e
			}
		} else if update.Kind == source.FollowAppend {
			if err = o.publishFollowVersion(ctx, r, update, false); err != nil {
				return err
			}
		}
		if err = o.browseMetadata(ctx, r); err != nil {
			return err
		}
		select {
		case o.progress <- DesktopEvent{Kind: "Follow" + string(update.Kind), DocumentID: r.source.Document.Snapshot().ID, Bytes: update.Offset, Revision: r.source.Document.Snapshot().Revision}:
		default:
		}
	}
	return nil
}

// followStatusText переводит closed enum в понятный статус без текста/пути файла.
func followStatusText(kind source.FollowEventKind) string {
	switch kind {
	case source.FollowAppend:
		return "Файл дописан"
	case source.FollowTruncated:
		return "Файл усечён"
	case source.FollowReplaced:
		return "Файл заменён"
	case source.FollowMissing:
		return "Файл по пути отсутствует; показан прежний кадр"
	case source.FollowReadFailed:
		return "Ошибка наблюдения; показан прежний кадр"
	default:
		return "Наблюдение включено"
	}
}

// closeSource отделяет cleanup от отменённой полезной работы. Если readonly
// owner завершился, физический Wait снимает fence до следующего обращения State.
func (o *desktopOwner) closeSource(ctx context.Context, file *worker.RemoteFile) error {
	cleanup, cancel := worker.Detached(ctx)
	defer cancel()
	id, oldGeneration := file.WorkerBinding()
	closeErr := file.Close(cleanup)
	if closeErr == nil {
		return nil
	}
	_, err := o.pool.RecoverReadOnly(cleanup, o.options.WorkerExecutable)
	if err != nil {
		return errors.Join(closeErr, err)
	}
	if id < 2 || id > 3 {
		return closeErr
	}
	current, bindingErr := o.pool.SlotGeneration(id)
	if bindingErr != nil || current <= oldGeneration {
		return errors.Join(closeErr, bindingErr)
	}
	if err = waitPoolReady(cleanup, o.pool); err != nil {
		return err
	}
	return nil
}
