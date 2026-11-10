package worker

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"path/filepath"
	"strconv"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// DirectoryWalker обходит область через один открытый каталог и дисковую FIFO.
// Полный список путей/рекурсивный стек descriptors в RAM не создаётся.
// Один экземпляр используется последовательно одним scope coordinator.
type DirectoryWalker struct {
	// Pool обслуживает readonly Directory/Source I/O; Queue принадлежит Bulk cache owner.
	Pool  *Pool
	Queue *search.PathQueue
	// ExcludedRoots содержит только собственные служебные каталоги приложения:
	// их исключение предотвращает поиск в растущем payload самого текущего поиска.
	ExcludedRoots []string
	// Resume задаётся только новому walker после Wait/обследования прошлого owner
	// и OpenPathQueue на сохранённой границе; nil начинает новый обход.
	Resume *search.DirectoryCursor
	// cursor доступен во время visit; started запрещает слепой повтор Walk.
	cursor  *search.DirectoryCursor
	started bool
}

// Checkpoint синхронизирует queue и возвращает cursor перед текущим visit.
// ctx ограничивает I/O; вызывается coordinator при сохранении search checkpoint.
// Возвращает ошибку вне visit/после сбоя; имена/пути не записываются в диагностику.
func (w *DirectoryWalker) Checkpoint(ctx context.Context) (search.DirectoryCursor, error) {
	if w == nil || ctx == nil || w.cursor == nil {
		return search.DirectoryCursor{}, ErrProtocol
	}
	if err := w.Queue.Sync(ctx); err != nil {
		return search.DirectoryCursor{}, err
	}
	cursor := *w.cursor
	cursor.Queue = w.Queue.Boundary()
	return cursor, nil
}

// skippedWalkError отличает обычный отказ файла от deadline/IOStalled, после
// которого нельзя продолжать обращаться к тому же необследованному ресурсу.
func skippedWalkError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrIOStalled) || errors.Is(err, ErrResourceBlocked) {
		return false
	}
	var remote *RemoteError
	if !errors.As(err, &remote) {
		return false
	}
	switch remote.Code {
	case "AccessDenied", "NotFound", "UnsafeSource", "InvalidEncoding", "IOFailure", "InvalidRequest":
		return true
	}
	return false
}

// excluded проверяет только lexical принадлежность своему protected state;
// файловые ссылки/типы дополнительно проверяются worker при открытии.
func (w *DirectoryWalker) excluded(path string) bool {
	for _, root := range w.ExcludedRoots {
		if source.WithinRoot(root, path) {
			return true
		}
	}
	return false
}

// Walk перечисляет root без следования ссылкам; recursive использует Queue для
// вложенных каталогов. ctx содержит OperationID и управляет отменой. visit получает
// проверенную SourceVersion либо явный пропуск и выполняется синхронно. Возвращает
// ошибку queue/I/O/visit; обычный отказ отдельного файла перечисляется отдельно.
func (w *DirectoryWalker) Walk(ctx context.Context, root string, recursive bool, visit func(search.Candidate) error) error {
	if w == nil || ctx == nil || w.Pool == nil || w.Queue == nil || visit == nil || !filepath.IsAbs(root) || !utf8.ValidString(root) || w.started {
		return ErrProtocol
	}
	for _, excluded := range w.ExcludedRoots {
		if !filepath.IsAbs(excluded) || !utf8.ValidString(excluded) {
			return ErrProtocol
		}
	}
	w.started = true
	defer func() { w.cursor = nil }()
	if w.Resume != nil {
		if !source.WithinRoot(root, w.Resume.Directory) || !utf8.ValidString(w.Resume.Directory) || w.Resume.Queue != w.Queue.Boundary() {
			return search.ErrCheckpointCorrupt
		}
		if err := w.walkDirectory(ctx, w.Resume.Directory, recursive, visit); err != nil {
			return err
		}
		w.Resume = nil
	} else {
		if err := w.Queue.Push(ctx, root); err != nil {
			return err
		}
	}
	for {
		path, ok, err := w.Queue.Pop(ctx)
		if err != nil || !ok {
			return err
		}
		if !source.WithinRoot(root, path) {
			return ErrProtocol
		}
		if w.excluded(path) {
			if path == root {
				return source.ErrOutsideScope
			}
			if err = visit(search.Candidate{Path: path, SkipReason: "PrivateStateExcluded"}); err != nil {
				return err
			}
			continue
		}
		err = w.walkDirectory(ctx, path, recursive, visit)
		if err != nil {
			return err
		}
	}
}

// walkDirectory держит ровно одну directory capability; callback может выполнять
// поиск файла, но не удерживает все имена дерева или файловые descriptors пути.
func (w *DirectoryWalker) walkDirectory(ctx context.Context, path string, recursive bool, visit func(search.Candidate) error) (failure error) {
	digest := sha256.New()
	processed := uint64(0)
	resume := w.Resume
	verified := resume == nil
	checkpoint := func() {
		c := search.DirectoryCursor{Directory: path, Entries: processed, Queue: w.Queue.Boundary()}
		copy(c.PrefixSHA256[:], digest.Sum(nil))
		w.cursor = &c
	}
	advance := func(entry platform.DirectoryEntry) error {
		if processed == math.MaxUint64 {
			return search.ErrResource
		}
		var length [16]byte
		binary.LittleEndian.PutUint64(length[:8], uint64(len(entry.Name)))
		binary.LittleEndian.PutUint64(length[8:], uint64(len(entry.Kind)))
		digest.Write(length[:])
		digest.Write(entry.Name)
		digest.Write([]byte(entry.Kind))
		processed++
		return nil
	}
	verify := func() error {
		if verified || processed != resume.Entries {
			return nil
		}
		var prefix [32]byte
		copy(prefix[:], digest.Sum(nil))
		if prefix != resume.PrefixSHA256 {
			return search.ErrStaleArea
		}
		verified = true
		return nil
	}
	if err := verify(); err != nil {
		return err
	}
	checkpoint()
	resources := []ResourceKey{{Generation: 1}}
	directory, err := w.Pool.OpenSearchDirectory(ctx, path, resources)
	if directory != nil {
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			failure = errors.Join(failure, directory.Close(cleanup))
		}()
	}
	if err != nil {
		if skippedWalkError(err) {
			if !verified {
				return search.ErrStaleArea
			}
			return visit(search.Candidate{Path: path, Error: err})
		}
		return err
	}
	for {
		entries, eof, err := directory.ReadPage(ctx)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !verified {
				if err = advance(entry); err != nil {
					return err
				}
				if err = verify(); err != nil {
					return err
				}
				continue
			}
			checkpoint()
			if err = w.walkEntry(ctx, path, recursive, entry, resources, visit); err != nil {
				return err
			}
			if err = advance(entry); err != nil {
				return err
			}
		}
		if eof {
			if !verified {
				return search.ErrStaleArea
			}
			return nil
		}
	}
}

// walkEntry обрабатывает один элемент; prefix cursor ещё указывает перед ним.
func (w *DirectoryWalker) walkEntry(ctx context.Context, path string, recursive bool, entry platform.DirectoryEntry, resources []ResourceKey, visit func(search.Candidate) error) error {
	var err error
	name := string(entry.Name)
	if !utf8.ValidString(name) {
		// Display label сохраняет escapes, а raw имя не передаётся через
		// JSON string с молчаливой заменой на U+FFFD и не открывается.
		if err = visit(search.Candidate{Path: filepath.Join(path, strconv.QuoteToASCII(name)), Error: source.ErrInvalidPath, SkipReason: "UnsupportedNameEncoding"}); err != nil {
			return err
		}
		return nil
	}
	if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
		return ErrProtocol
	}
	child := filepath.Join(path, name)
	if w.excluded(child) {
		if err = visit(search.Candidate{Path: child, SkipReason: "PrivateStateExcluded"}); err != nil {
			return err
		}
		return nil
	}
	switch entry.Kind {
	case "Directory":
		if recursive {
			if err = w.Queue.Push(ctx, child); err != nil {
				return err
			}
		}
	case "Link":
		if err = visit(search.Candidate{Path: child, Link: true}); err != nil {
			return err
		}
	case "Other":
		if err = visit(search.Candidate{Path: child, SkipReason: "NotRegular"}); err != nil {
			return err
		}
	case "File":
		metadata, err := (RemoteInspector{Pool: w.Pool, Role: ViewportRole, Resources: resources}).Inspect(ctx, child)
		if err != nil {
			if skippedWalkError(err) {
				if err = visit(search.Candidate{Path: child, Error: err}); err != nil {
					return err
				}
				return nil
			}
			return err
		}
		version := source.SourceVersion{Generation: 1, Identity: metadata.Identity, Size: metadata.Size, Modified: metadata.Modified, HasFullHash: metadata.HasFullHash, FullHash: metadata.FullHash}
		if err = visit(search.Candidate{Path: child, Version: version}); err != nil {
			return err
		}
	default:
		return ErrProtocol
	}
	return nil
}

// Компилятор проверяет общий area planner без файлового I/O в UI.
var _ search.DirectoryWalker = (*DirectoryWalker)(nil)
