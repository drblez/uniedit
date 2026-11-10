package document

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
)

// PageKind — вид ссылки схемы UER1. Kind входит в проверку достижимости:
// один ID с разными kind/checksum не может считаться двумя допустимыми страницами.
type PageKind byte

// Виды защищённых страниц: TreePage — piece-узел, RootPage — голова root,
// HistoryEntryPage — undo-запись, HistoryPage — голова истории, RedoPage —
// redo-ссылка, StoreSealPage — descriptor raw store, CataloguePage — голова
// каталога stores, CatalogueNodePage — AVL-узел этого каталога. Код 6 не занят.
const (
	TreePage          PageKind = 1
	RootPage          PageKind = 2
	HistoryEntryPage  PageKind = 3
	HistoryPage       PageKind = 4
	RedoPage          PageKind = 5
	StoreSealPage     PageKind = 7
	CataloguePage     PageKind = 8
	CatalogueNodePage PageKind = 9
)

// valid принимает только известные схемой виды страниц, включая пропуск кода 6.
func (kind PageKind) valid() bool {
	return kind >= TreePage && kind <= RedoPage || kind == StoreSealPage || kind == CataloguePage || kind == CatalogueNodePage
}

// RetainedPage связывает защищённую ссылку Ref и ожидаемый вид Kind
// при обходе графа удерживаемых поколений.
type RetainedPage struct {
	Ref  PageRef
	Kind PageKind
}

// CompactStats считает страницы: HighWater — исходная верхняя граница ID,
// Copied — достижимые скопированные страницы, Discarded — исключённые страницы.
type CompactStats struct{ HighWater, Copied, Discarded uint64 }

// StoreSealResolver удерживает immutable raw store и возвращает его проверенный
// descriptor. Его файлы нельзя удалять вместе со старым metadata generation.
// Проверка полного hash и физические I/O leases остаются обязанностью владельца.
type StoreSealResolver func(context.Context, Piece) (StoreDescriptor, error)

// CompactPages строит новое разреженное metadata generation с прежними ID/SHA.
// Источник открыт readonly; destination и marks — отдельные пустые собственные
// файлы. Граф DAG имеет ссылки только к меньшим ID, поэтому очередь заменена
// обратным проходом по дисковым marks (48 байт/ID), без RAM set/таблицы на документ.
// History.Previous — сильная ссылка схемы 1: сохраняются и прежние головы.
// Оба файла остаются draft при любой ошибке. Метод не публикует manifest и ничего
// не удаляет; caller проверяет heads, публикует поколение и ожидает прежних owners.
func (s *PageStore) CompactPages(ctx context.Context, destination, marks PageBackend, retained func(context.Context, func(RetainedPage) error) error, stores StoreSealResolver, progress func(CompactStats) error) (stats CompactStats, failure error) {
	if s == nil || ctx == nil || destination == nil || marks == nil || retained == nil || stores == nil {
		return stats, ErrInvalid
	}
	snapshot := s.Stats()
	if !snapshot.ReadOnly {
		return stats, ErrReadOnly
	}
	stats.HighWater = snapshot.Pages
	if stats.HighWater == 0 || stats.HighWater > math.MaxInt64/PageBytes {
		return stats, ErrInvalid
	}
	for _, backend := range []PageBackend{destination, marks} {
		size, err := backend.Size(ctx)
		if err != nil {
			return stats, err
		}
		if size != 0 {
			return stats, ErrInvalid
		}
	}
	write := func(backend PageBackend, data []byte, offset uint64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := backend.WriteAt(ctx, data, int64(offset))
		if err != nil {
			return err
		}
		if n != len(data) {
			return io.ErrShortWrite
		}
		return nil
	}
	read := func(backend PageBackend, data []byte, offset uint64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := backend.ReadAt(ctx, data, int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n != len(data) {
			return io.ErrUnexpectedEOF
		}
		return nil
	}
	// Расширение собственных пустых draft files без truncate старого поколения.
	if err := write(destination, []byte{0}, stats.HighWater*PageBytes-1); err != nil {
		return stats, err
	}
	if err := write(marks, []byte{0}, stats.HighWater*48-1); err != nil {
		return stats, err
	}
	marked := uint64(0)
	mark := func(page RetainedPage) error {
		if !page.Kind.valid() || page.Ref.ID == 0 || page.Ref.ID > stats.HighWater || page.Ref.Checksum == ([32]byte{}) {
			return ErrCorruptPage
		}
		var data [48]byte
		offset := (page.Ref.ID - 1) * 48
		if err := read(marks, data[:], offset); err != nil {
			return err
		}
		if data[0] != 0 {
			if data[0] != byte(page.Kind) || string(data[8:40]) != string(page.Ref.Checksum[:]) {
				return ErrCorruptPage
			}
			return nil
		}
		data[0] = byte(page.Kind)
		copy(data[8:40], page.Ref.Checksum[:])
		if err := write(marks, data[:], offset); err != nil {
			return err
		}
		marked++
		return nil
	}
	if err := retained(ctx, mark); err != nil {
		return stats, err
	}
	if marked == 0 {
		return stats, ErrInvalid
	}
	for id := stats.HighWater; id > 0; id-- {
		var data [48]byte
		if err := read(marks, data[:], (id-1)*48); err != nil {
			return stats, err
		}
		if data[0] == 0 {
			continue
		}
		ref := PageRef{ID: id}
		copy(ref.Checksum[:], data[8:40])
		page, err := s.readPage(ctx, ref, data[0])
		if err != nil {
			return stats, err
		}
		child := func(next RetainedPage) error {
			if next.Ref.ID == 0 {
				if next.Ref != (PageRef{}) {
					return ErrCorruptPage
				}
				return nil
			}
			if next.Ref.ID >= id {
				return ErrCorruptPage
			}
			return mark(next)
		}
		if err = s.compactEdges(ctx, ref, PageKind(data[0]), page, child, stores); err != nil {
			return stats, err
		}
		if err = write(destination, page[:], (id-1)*PageBytes); err != nil {
			return stats, err
		}
		stats.Copied++
		if progress != nil {
			if err = progress(stats); err != nil {
				return stats, err
			}
		}
	}
	if stats.Copied != marked {
		return stats, ErrCorruptPage
	}
	if err := destination.Sync(ctx); err != nil {
		return stats, err
	}
	// Перечитать новый файл через пустой cache: успех Write/Sync не доказывает байты.
	verified, err := OpenRecoveryPageStore(ctx, destination, 1024)
	if err != nil {
		return stats, err
	}
	if verified.Stats().Pages != stats.HighWater || verified.Stats().TailBytes != 0 {
		return stats, ErrCorruptPage
	}
	for id := uint64(1); id <= stats.HighWater; id++ {
		var data [48]byte
		if err = read(marks, data[:], (id-1)*48); err != nil {
			return stats, err
		}
		if data[0] == 0 {
			continue
		}
		ref := PageRef{ID: id}
		copy(ref.Checksum[:], data[8:40])
		if _, err = verified.readPage(ctx, ref, data[0]); err != nil {
			return stats, err
		}
	}
	stats.Discarded = stats.HighWater - stats.Copied
	return stats, nil
}

// compactEdges проверяет страницу по её виду и передаёт сильные дочерние ссылки, сверяя raw store seals.
func (s *PageStore) compactEdges(ctx context.Context, ref PageRef, kind PageKind, page [PageBytes]byte, child func(RetainedPage) error, stores StoreSealResolver) error {
	add := func(r PageRef, k PageKind) error { return child(RetainedPage{Ref: r, Kind: k}) }
	switch kind {
	case RootPage:
		root, err := LoadRoot(ctx, s, ref)
		if err != nil {
			return err
		}
		return add(root.tree.Ref, TreePage)
	case TreePage:
		node := treeNode{Left: getLink(page[16:96]), Right: getLink(page[96:176]), Piece: getPiece(page[176:240])}
		if _, err := nodeSummary(node); err != nil {
			return err
		}
		if int(node.Left.Height)-int(node.Right.Height) > 1 || int(node.Right.Height)-int(node.Left.Height) > 1 {
			return ErrCorruptPage
		}
		for _, link := range []treeLink{node.Left, node.Right} {
			if link.Ref.ID != 0 {
				if _, err := (&Root{store: s}).node(ctx, link); err != nil {
					return err
				}
			}
			if err := add(link.Ref, TreePage); err != nil {
				return err
			}
		}
		descriptor, err := stores(ctx, node.Piece)
		if err != nil {
			return err
		}
		if descriptor.ID != node.Piece.StoreID || descriptor.Generation != node.Piece.Generation || descriptor.Bytes != node.Piece.StoreBytes || descriptor.Kind != node.Piece.Kind || descriptor.Encoding != node.Piece.Encoding {
			return ErrStale
		}
		protected, err := LoadStoreDescriptor(ctx, s, descriptor.Seal)
		if err != nil {
			return err
		}
		if protected != descriptor {
			return ErrStale
		}
		return add(descriptor.Seal, StoreSealPage)
	case HistoryPage:
		history, err := LoadHistory(ctx, s, ref)
		if err != nil {
			return err
		}
		state := history.current()
		for _, item := range []RetainedPage{{state.Snapshot.Root, RootPage}, {state.Base, RootPage}, {state.Cursor, HistoryEntryPage}, {state.Redo, RedoPage}, {state.Previous, HistoryPage}} {
			if err = child(item); err != nil {
				return err
			}
		}
		return nil
	case HistoryEntryPage:
		entry, err := (&History{store: s}).entry(ctx, ref)
		if err != nil {
			return err
		}
		for _, item := range []RetainedPage{{entry.Before, RootPage}, {entry.After, RootPage}, {entry.Parent, HistoryEntryPage}} {
			if err = child(item); err != nil {
				return err
			}
		}
		return nil
	case RedoPage:
		entry, next := getRef(page[16:56]), getRef(page[56:96])
		if entry.ID == 0 {
			return ErrCorruptPage
		}
		if err := add(entry, HistoryEntryPage); err != nil {
			return err
		}
		return add(next, RedoPage)
	case CataloguePage:
		catalogue, err := LoadStoreCatalogue(ctx, s, ref)
		if err != nil {
			return err
		}
		return add(catalogue.tree.Ref, CatalogueNodePage)
	case CatalogueNodePage:
		node := catalogueNode{Left: getCatalogueLink(page[16:72]), Right: getCatalogueLink(page[72:128]), ID: binary.LittleEndian.Uint64(page[128:136]), Generation: binary.LittleEndian.Uint64(page[136:144]), Seal: getRef(page[144:184])}
		summary, err := catalogueSummary(node)
		if err != nil {
			return err
		}
		summary.Ref = ref
		catalogue := &StoreCatalogue{store: s}
		if _, err = catalogue.node(ctx, summary); err != nil {
			return err
		}
		descriptor, err := LoadStoreDescriptor(ctx, s, node.Seal)
		if err != nil {
			return err
		}
		if descriptor.ID != node.ID || descriptor.Generation != node.Generation {
			return ErrCorruptPage
		}
		for _, item := range []RetainedPage{{node.Left.Ref, CatalogueNodePage}, {node.Right.Ref, CatalogueNodePage}, {node.Seal, StoreSealPage}} {
			if err = child(item); err != nil {
				return err
			}
		}
		return nil
	case StoreSealPage:
		p := page[16:]
		if binary.LittleEndian.Uint64(p[:8]) == 0 || binary.LittleEndian.Uint64(p[8:16]) == 0 || binary.LittleEndian.Uint64(p[16:24]) > math.MaxInt64 || (PieceKind(p[24]) != BasePiece && PieceKind(p[24]) != AddPiece) || encodingByte(byteEncoding(p[25])) == 0 {
			return ErrCorruptPage
		}
		return nil
	default:
		return ErrCorruptPage
	}
}
