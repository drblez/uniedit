package app

import (
	"context"
	"errors"
	"io"
	"path/filepath"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// SearchInput владеет readonly capabilities одного поискового источника.
// Input заимствует эти capabilities до Close; массив текста не материализуется.
type SearchInput struct {
	// DisplayName сохраняет имя буферного снимка, не текущего файла после Save As.
	DisplayName string
	// Input передаётся в search.Job и сохраняет точные исходные координаты.
	Input search.JobInput
	// file/directory закрываются после окончания чтения; nil для другого типа input.
	file      *worker.RemoteFile
	directory *worker.RemoteDirectory
}

// Close освобождает worker capabilities в пределах ctx. Вызывающий после отмены
// использует отдельный cleanup context и сохраняет pin до Close/Wait владельца.
// Ошибка не объявляет ресурс освобождённым; повтор следует правилам RemoteFile.
func (s *SearchInput) Close(ctx context.Context) error {
	if s == nil || ctx == nil {
		return search.ErrInvalid
	}
	var failure error
	if s.file != nil {
		failure = s.file.Close(ctx)
	}
	if s.directory != nil {
		failure = errors.Join(failure, s.directory.Close(ctx))
	}
	return failure
}

// OpenSearchFile открывает только дисковую версию target через Viewport worker.
// rootID — уникальный SourceRoot набора; explicit, если задан, выбирает strict
// codec до чтения. Иначе используются BOM/UTF-8 без эвристического legacy fallback.
// scratch хранит одну длинную строку. Возвращает input либо ошибку версии/I/O/
// формата; ненулевой input нужно Close даже вместе с ошибкой открытия.
func OpenSearchFile(ctx context.Context, pool *worker.Pool, target search.SearchTarget, rootID document.RootID, explicit *document.Format, scratch search.LineScratch) (*SearchInput, error) {
	return openSearchFile(ctx, pool, target, rootID, explicit, scratch, false)
}

// openSearchFile допускает append только для явно принятого префикса открытой
// Browse-вкладки. Каталог и прочие public callers сохраняют строгую версию.
func openSearchFile(ctx context.Context, pool *worker.Pool, target search.SearchTarget, rootID document.RootID, explicit *document.Format, scratch search.LineScratch, allowAppend bool) (*SearchInput, error) {
	if ctx == nil || pool == nil || target.Version.Source == nil || target.Version.Source.Validate() != nil || !filepath.IsAbs(target.Path) || rootID == 0 || explicit != nil && explicit.Validate() != nil {
		return nil, search.ErrInvalid
	}
	version := *target.Version.Source
	resources := []worker.ResourceKey{{VolumeID: version.Identity.VolumeID, Generation: version.Generation, Known: true}}
	file, err := pool.OpenSource(ctx, worker.ViewportRole, target.Path, resources)
	if file == nil {
		return nil, err
	}
	input := &SearchInput{file: file}
	if err != nil {
		return input, err
	}
	expected := source.FileSource{Version: version}
	observed := observedSource
	if allowAppend {
		observed = observedBrowseSource
	}
	verify := func(ctx context.Context) error {
		metadata, err := file.SourceMetadata(ctx)
		if err != nil {
			return err
		}
		if !observed(expected, metadata) {
			return source.ErrStaleSource
		}
		// Проверка того же открытого объекта не замечает replace по пути. Отдельный
		// readonly open/stat/close проверяет также актуальное имя до каждого Commit.
		metadata, err = (worker.RemoteInspector{Pool: pool, Role: worker.ViewportRole, Resources: resources}).Inspect(ctx, target.Path)
		if err != nil {
			return errors.Join(source.ErrStaleSource, err)
		}
		if !observed(expected, metadata) {
			return source.ErrStaleSource
		}
		return nil
	}
	if err = verify(ctx); err != nil {
		return input, err
	}
	var prefix [4]byte
	count := min(version.Size, uint64(len(prefix)))
	n, err := file.ReadAt(ctx, prefix[:count], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return input, err
	}
	if uint64(n) != count {
		return input, source.ErrStaleSource
	}
	format, _, err := probeSourceFormat(prefix[:n])
	if explicit != nil {
		format, err = *explicit, nil
	}
	if err != nil {
		return input, err
	}
	input.Input, err = search.NewFileInput(target.Version, rootID, format, &searchReadAhead{reader: file, size: version.Size}, verify, scratch)
	return input, err
}

// SearchRootBinding адресует immutable metadata закреплённого снимка буфера.
// Владелец удерживает RootSnapshot pin до окончания всех I/O owners поиска.
type SearchRootBinding struct {
	// DisplayName — неизменное имя источника для панели/экспорта; не участвует в query hash.
	DisplayName string
	// Version содержит DocumentID/RootID/revision без дисковой SourceVersion.
	Version search.SearchVersion
	// Metadata/Root/Catalogue принадлежат одному защищённому поколению документа.
	Metadata        platform.ObjectName
	Root, Catalogue document.PageRef
	// Pages — число полных metadata страниц на момент взятия pin.
	Pages uint64
}

// OpenSearchRoot читает binding из protected statePath через отдельный Viewport
// capability. ctx ограничивает I/O; scratch хранит длинную строку. Версия pin и
// binding сверяются до чтения pieces; root не сериализуется в полный UTF-8 файл.
// Возвращает input либо ошибку schema/версии/I/O; ненулевой input нужно Close,
// сам RootSnapshot остаётся у вызывающего.
func OpenSearchRoot(ctx context.Context, pool *worker.Pool, statePath string, binding SearchRootBinding, scratch search.LineScratch) (*SearchInput, error) {
	if ctx == nil || pool == nil || binding.Version.Source != nil || binding.Version.DocumentID == 0 || binding.Version.RootID == 0 || binding.Version.Revision == 0 {
		return nil, search.ErrInvalid
	}
	directory, err := pool.OpenRootForRole(ctx, worker.ViewportRole, statePath, []worker.ResourceKey{{Generation: binding.Metadata.Generation}})
	if directory == nil {
		return nil, err
	}
	input := &SearchInput{directory: directory, DisplayName: binding.DisplayName}
	if err != nil {
		return input, err
	}
	metadata, err := directory.Object(binding.Metadata, false)
	if err != nil {
		return input, err
	}
	// State может дописывать новую версию параллельно. Только полный pinned root
	// доступен поиску; собственный незавершённый хвост metadata не делает его stale.
	pages, err := document.OpenPinnedPageStore(ctx, metadata, 256<<10, binding.Pages)
	if err != nil {
		return input, err
	}
	root, err := document.LoadRoot(ctx, pages, binding.Root)
	if err != nil {
		return input, err
	}
	if root.ID() != binding.Version.RootID {
		return input, source.ErrStaleSource
	}
	catalogue, err := document.LoadStoreCatalogue(ctx, pages, binding.Catalogue)
	if err != nil {
		return input, err
	}
	resolver := session.CatalogueResolver{Pages: pages, Catalogue: catalogue, Open: func(ctx context.Context, descriptor document.StoreDescriptor) (session.StoreFile, error) {
		return openRemoteStore(ctx, directory, descriptor)
	}}
	input.Input, err = search.NewRootInput(binding.Version, root, resolver, scratch)
	return input, err
}
