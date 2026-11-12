package app

import (
	"bytes"
	"context"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// OpenedSource связывает проверенный Source с Document/View и bounded первой
// Page. ReadOnlyRequested сохраняет право пользователя при последующей
// подготовке Edit, ReadableBytes исключает только неполный scalar live EOF.
// Сам объект не содержит file descriptor, physical owner остаётся в Pool.
type OpenedSource struct {
	Source            source.FileSource
	Document          *document.Document
	View              *view.View
	Page              view.ViewportPage
	ReadOnlyRequested bool
	// ReadableBytes ограничивает только неполный scalar у live EOF, не файл.
	ReadableBytes document.Count
}

// probeSourceFormat распознаёт UTF BOM только по короткому prefix; отсутствие
// BOM оставляет UTF-8 без угадывания legacy кодировки. Префиксы UTF-32 не
// отвергаются, потому что открываться должен любой файл: FF FE 00 00 читается
// как UTF-16LE с BOM, 00 00 FE FF — как UTF-8 без BOM.
func probeSourceFormat(prefix []byte) (document.Format, uint64, error) {
	format := document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}
	switch {
	case bytes.HasPrefix(prefix, []byte{0xef, 0xbb, 0xbf}):
		format.BOM = true
		return format, 3, nil
	case bytes.HasPrefix(prefix, []byte{0xff, 0xfe}):
		format.Encoding = document.UTF16LE
		format.BOM = true
		return format, 2, nil
	case bytes.HasPrefix(prefix, []byte{0xfe, 0xff}):
		format.Encoding = document.UTF16BE
		format.BOM = true
		return format, 2, nil
	}
	return format, 0, nil
}

// observedSource сверяет regular/readable/no-symlink metadata с ожидаемой
// наблюдаемой версией, не выдавая сравнение за CAS с внешним писателем.
func observedSource(expected source.FileSource, metadata source.Metadata) bool {
	actual := source.SourceVersion{Generation: expected.Version.Generation, Identity: metadata.Identity, Size: metadata.Size, Modified: metadata.Modified, HasFullHash: metadata.HasFullHash, FullHash: metadata.FullHash}
	return metadata.Regular && !metadata.LinksFollowed && metadata.Permissions.Readable && metadata.Volume != source.VirtualVolume && expected.Version.ObservedEqual(actual)
}

// observedBrowseSource допускает дописанный хвост при чтении принятого префикса
// лога. Тот же размер с новым mtime, усечение, смена identity и отказ доступа
// остаются изменением источника. Это наблюдение metadata, не CAS и не доказательство
// неизменности произвольно переписанного префикса при одновременном росте файла.
func observedBrowseSource(expected source.FileSource, metadata source.Metadata) bool {
	if observedSource(expected, metadata) {
		return true
	}
	return metadata.Regular && !metadata.LinksFollowed && metadata.Permissions.Readable && metadata.Volume != source.VirtualVolume && metadata.Identity == expected.Version.Identity && metadata.Size > expected.Version.Size
}

// ReadOpenedSource строит первый ограниченный экран SourceRoot Browse. До
// автономной base/WAL нет Edit и нет обещания защищённой истории. Отдельный
// пользовательский Edit action переводит ту же модель в защищённый root.
// Caller резервирует peak перед вызовом; source открывает/закрывает только worker.
func ReadOpenedSource(ctx context.Context, pool *worker.Pool, ticket *OpenTicket, pageBytes uint32) (*OpenedSource, error) {
	return readOpenedFormat(ctx, pool, ticket, pageBytes, nil)
}

// readOpenedFormat применяет явную кодировку до первого декодирования; BOM
// проверяется тем же строгим codec, а не удаляется по догадке о legacy файле.
func readOpenedFormat(ctx context.Context, pool *worker.Pool, ticket *OpenTicket, pageBytes uint32, explicit *document.Format) (result *OpenedSource, failure error) {
	if ctx == nil || pool == nil || ticket == nil {
		return nil, ErrInvalid
	}
	expected := ticket.Source()
	resources := []worker.ResourceKey{{VolumeID: expected.Version.Identity.VolumeID, Generation: expected.Version.Generation, Known: true}}
	file, err := pool.OpenSource(ctx, worker.ViewportRole, expected.CanonicalPath, resources)
	if file != nil {
		defer func() {
			failure = errors.Join(failure, file.Close(ctx))
			if failure != nil {
				result = nil
			}
		}()
	}
	if err != nil {
		return nil, err
	}
	metadata, err := file.SourceMetadata(ctx)
	if err != nil {
		return nil, err
	}
	if !observedSource(expected, metadata) && !(ticket.browseOnly && observedBrowseSource(expected, metadata)) {
		return nil, source.ErrStaleSource
	}
	var prefix [4]byte
	count := min(uint64(len(prefix)), expected.Version.Size)
	if count != 0 {
		n, err := file.ReadAt(ctx, prefix[:count], 0)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if uint64(n) != count {
			return nil, source.ErrStaleSource
		}
	}
	format, bom, err := probeSourceFormat(prefix[:count])
	if explicit != nil {
		format = *explicit
		var preamble []byte
		preamble, err = source.Preamble(format)
		bom = uint64(len(preamble))
		if err == nil && (bom > count || !bytes.Equal(prefix[:bom], preamble)) {
			err = source.ErrBOM
		}
	}
	if err != nil {
		return nil, err
	}
	rootID := document.RootID(expected.ID)
	first := document.DocPosition{RootID: rootID, PieceID: 1}
	request := view.ViewportRequest{DocumentID: document.DocumentID(expected.ID), RootID: rootID, Revision: 1, WindowGeneration: 2, Start: first, PageBytes: pageBytes, FragmentBytes: view.MaxFragmentBytes}
	reader, err := source.NewPagedReader(file, expected.Version, source.PageConfig{PageBytes: 64 << 10})
	if err != nil {
		return nil, err
	}
	visible := document.Count{}
	if ticket.browseOnly {
		tail, tailErr := source.NewFollowTail(ctx, file, expected.Version, format)
		if tailErr != nil {
			return nil, tailErr
		}
		visible = document.Count{Known: true, Value: expected.Version.Size - bom - uint64(tail.Snapshot().PendingBytes)}
	}
	readable := expected.Version.Size - bom
	if visible.Known {
		readable = visible.Value
	}
	page, err := view.ReadProjection(ctx, reader, request, view.RawProjection{PieceID: 1, FileStart: bom, Length: readable, Encoding: format.Encoding, OriginalLine: view.LineReference{Number: document.Count{Value: 1, Known: true}, Start: first}}, nil)
	if err != nil {
		return nil, err
	}
	format.InsertionEOL, err = sourcePageEOL(ctx, file, page, format.Encoding, bom, expected.Version.Size)
	if err != nil {
		return nil, err
	}
	metadata, err = file.SourceMetadata(ctx)
	if err != nil {
		return nil, err
	}
	if !observedSource(expected, metadata) && !(ticket.browseOnly && observedBrowseSource(expected, metadata)) {
		return nil, source.ErrStaleSource
	}
	doc, err := document.NewDocument(document.DocumentOptions{ID: document.DocumentID(expected.ID), RootID: rootID, SourceID: expected.ID, Mode: document.Browse, Format: format, Recovery: document.NoRecovery})
	if err != nil {
		return nil, err
	}
	state, err := view.New(view.ViewState{ID: view.ViewID(expected.ID), DocumentID: doc.Snapshot().ID, RootID: rootID, Revision: 1, Mode: view.Browse, Projection: view.NoNativeBuffer, Cursor: first, Viewport: first})
	if err != nil {
		return nil, err
	}
	return &OpenedSource{Source: expected, Document: doc, View: state, Page: page, ReadOnlyRequested: ticket.ReadOnly(), ReadableBytes: visible}, nil
}

// Смотрим и через fragment boundary: CR/LF могут оказаться в соседних порциях.
// Если первый CR завершает страницу, один bounded lookahead различает CR/CRLF.
func sourcePageEOL(ctx context.Context, file source.ReadAtBackend, page view.ViewportPage, encoding document.Encoding, bom, size uint64) (document.EOL, error) {
	pendingCR := false
	for _, fragment := range page.Fragments {
		for _, b := range fragment.Text {
			if pendingCR {
				if b == '\n' {
					return document.CRLF, nil
				}
				return document.CR, nil
			}
			if b == '\r' {
				pendingCR = true
				continue
			}
			if b == '\n' {
				return document.LF, nil
			}
		}
	}
	if !pendingCR {
		return document.LF, nil
	}
	if !page.More || len(page.Fragments) == 0 {
		return document.CR, nil
	}
	last := page.Fragments[len(page.Fragments)-1].Range.End.Offset + bom
	if last >= size {
		return document.CR, nil
	}
	count := uint64(1)
	if encoding == document.UTF16LE || encoding == document.UTF16BE {
		count = 2
	}
	count = min(count, size-last)
	var bytes [2]byte
	n, err := file.ReadAt(ctx, bytes[:count], int64(last))
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if uint64(n) != count {
		return "", source.ErrStaleSource
	}
	if encoding == document.UTF16LE {
		if count == 2 && bytes[0] == 10 && bytes[1] == 0 {
			return document.CRLF, nil
		}
	} else if encoding == document.UTF16BE {
		if count == 2 && bytes[0] == 0 && bytes[1] == 10 {
			return document.CRLF, nil
		}
	} else if bytes[0] == 10 {
		return document.CRLF, nil
	}
	return document.CR, nil
}
