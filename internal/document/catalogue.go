package document

import (
	"context"
	"encoding/binary"
	"errors"
)

// ErrStoreNotFound — immutable store отсутствует в каталоге.
var ErrStoreNotFound = errors.New("immutable store отсутствует в каталоге")

// catalogueLink хранит ссылку, число записей и высоту immutable AVL-поддерева.
type catalogueLink struct {
	Ref    PageRef
	Count  uint64
	Height uint16
}

// catalogueNode связывает ключ store ID/generation с seal и двумя дочерними поддеревьями.
type catalogueNode struct {
	Left, Right    catalogueLink
	ID, Generation uint64
	Seal           PageRef
}

// StoreCatalogue — отдельный индекс sealed stores, не второе дерево текста.
// Immutable AVL pages обеспечивают O(log S) lookup/Put и O(1) metadata в памяти.
// Он хранит protected refs; полные raw hashes проверяет recovery I/O owner.
type StoreCatalogue struct {
	store    *PageStore
	ref      PageRef
	document DocumentID
	tree     catalogueLink
}

// Reference возвращает защищённую страницу головы каталога c.
// Для её чтения требуется то же физическое поколение PageStore.
func (c *StoreCatalogue) Reference() PageRef { return c.ref }

// DocumentID возвращает идентичность буфера, которому принадлежит каталог c.
func (c *StoreCatalogue) DocumentID() DocumentID { return c.document }

// Count возвращает точное число пар store ID/generation в каталоге c.
func (c *StoreCatalogue) Count() uint64 { return c.tree.Count }

// catalogueZero проверяет, что зарезервированные байты страницы нулевые.
func catalogueZero(data []byte) bool {
	for _, value := range data {
		if value != 0 {
			return false
		}
	}
	return true
}

// validCatalogueLink проверяет канонический ноль либо ненулевую ссылку, счётчик и ограниченную высоту.
func validCatalogueLink(link catalogueLink) bool {
	if link.Ref.ID == 0 {
		return link == (catalogueLink{})
	}
	return link.Ref.Checksum != ([32]byte{}) && link.Count != 0 && link.Height != 0 && link.Height <= 93
}

// putCatalogueLink кодирует ссылку и агрегаты в фиксированное little-endian поле страницы.
func putCatalogueLink(data []byte, link catalogueLink) {
	putRef(data[:40], link.Ref)
	binary.LittleEndian.PutUint64(data[40:48], link.Count)
	binary.LittleEndian.PutUint16(data[48:50], link.Height)
}

// getCatalogueLink читает ссылку и агрегаты; семантику проверяет validCatalogueLink.
func getCatalogueLink(data []byte) catalogueLink {
	return catalogueLink{Ref: getRef(data[:40]), Count: binary.LittleEndian.Uint64(data[40:48]), Height: binary.LittleEndian.Uint16(data[48:50])}
}

// catalogueSummary проверяет узел и вычисляет число записей/высоту без публикации страницы.
func catalogueSummary(node catalogueNode) (catalogueLink, error) {
	if !validCatalogueLink(node.Left) || !validCatalogueLink(node.Right) || node.ID == 0 || node.Generation == 0 || node.Seal.ID == 0 || node.Seal.Checksum == ([32]byte{}) {
		return catalogueLink{}, ErrCorruptPage
	}
	count, err := Add64(node.Left.Count, node.Right.Count)
	if err != nil {
		return catalogueLink{}, err
	}
	count, err = Add64(count, 1)
	if err != nil {
		return catalogueLink{}, err
	}
	return catalogueLink{Count: count, Height: max(node.Left.Height, node.Right.Height) + 1}, nil
}

// catalogueCompare лексикографически сравнивает пары ID/generation и возвращает -1, 0 или 1.
func catalogueCompare(id, generation, otherID, otherGeneration uint64) int {
	if id < otherID || id == otherID && generation < otherGeneration {
		return -1
	}
	if id == otherID && generation == otherGeneration {
		return 0
	}
	return 1
}

// node читает страницу, проверяет резерв, агрегаты, порядок ссылок и AVL-баланс.
func (c *StoreCatalogue) node(ctx context.Context, link catalogueLink) (catalogueNode, error) {
	if !validCatalogueLink(link) || link.Ref.ID == 0 {
		return catalogueNode{}, ErrCorruptPage
	}
	page, err := c.store.readPage(ctx, link.Ref, byte(CatalogueNodePage))
	if err != nil {
		return catalogueNode{}, err
	}
	if !catalogueZero(page[66:72]) || !catalogueZero(page[122:128]) || !catalogueZero(page[184:pageBodyEnd]) {
		return catalogueNode{}, ErrCorruptPage
	}
	node := catalogueNode{Left: getCatalogueLink(page[16:72]), Right: getCatalogueLink(page[72:128]), ID: binary.LittleEndian.Uint64(page[128:136]), Generation: binary.LittleEndian.Uint64(page[136:144]), Seal: getRef(page[144:184])}
	if node.Left.Ref.ID >= link.Ref.ID || node.Right.Ref.ID >= link.Ref.ID || node.Seal.ID >= link.Ref.ID {
		return catalogueNode{}, ErrCorruptPage
	}
	summary, err := catalogueSummary(node)
	if err != nil {
		return catalogueNode{}, err
	}
	summary.Ref = link.Ref
	if summary != link || int(node.Left.Height)-int(node.Right.Height) > 1 || int(node.Right.Height)-int(node.Left.Height) > 1 {
		return catalogueNode{}, ErrCorruptPage
	}
	return node, nil
}

// makeNode добавляет новую immutable страницу узла с проверенными агрегатами и балансом.
func (c *StoreCatalogue) makeNode(ctx context.Context, node catalogueNode) (catalogueLink, error) {
	summary, err := catalogueSummary(node)
	if err != nil {
		return catalogueLink{}, err
	}
	if int(node.Left.Height)-int(node.Right.Height) > 1 || int(node.Right.Height)-int(node.Left.Height) > 1 {
		return catalogueLink{}, ErrInvalid
	}
	var payload [168]byte
	putCatalogueLink(payload[:56], node.Left)
	putCatalogueLink(payload[56:112], node.Right)
	binary.LittleEndian.PutUint64(payload[112:120], node.ID)
	binary.LittleEndian.PutUint64(payload[120:128], node.Generation)
	putRef(payload[128:], node.Seal)
	summary.Ref, err = c.store.appendPage(ctx, byte(CatalogueNodePage), payload[:])
	return summary, err
}

// balance копирует изменённый путь AVL и выполняет одинарные/двойные повороты без изменения старых страниц.
func (c *StoreCatalogue) balance(ctx context.Context, node catalogueNode) (catalogueLink, error) {
	if int(node.Left.Height) > int(node.Right.Height)+1 {
		left, err := c.node(ctx, node.Left)
		if err != nil {
			return catalogueLink{}, err
		}
		if left.Left.Height >= left.Right.Height {
			node.Left = left.Right
			right, err := c.makeNode(ctx, node)
			if err != nil {
				return catalogueLink{}, err
			}
			left.Right = right
			return c.makeNode(ctx, left)
		}
		pivot, err := c.node(ctx, left.Right)
		if err != nil {
			return catalogueLink{}, err
		}
		left.Right = pivot.Left
		node.Left = pivot.Right
		pivot.Left, err = c.makeNode(ctx, left)
		if err != nil {
			return catalogueLink{}, err
		}
		pivot.Right, err = c.makeNode(ctx, node)
		if err != nil {
			return catalogueLink{}, err
		}
		return c.makeNode(ctx, pivot)
	}
	if int(node.Right.Height) > int(node.Left.Height)+1 {
		right, err := c.node(ctx, node.Right)
		if err != nil {
			return catalogueLink{}, err
		}
		if right.Right.Height >= right.Left.Height {
			node.Right = right.Left
			left, err := c.makeNode(ctx, node)
			if err != nil {
				return catalogueLink{}, err
			}
			right.Left = left
			return c.makeNode(ctx, right)
		}
		pivot, err := c.node(ctx, right.Left)
		if err != nil {
			return catalogueLink{}, err
		}
		node.Right = pivot.Left
		right.Left = pivot.Right
		pivot.Left, err = c.makeNode(ctx, node)
		if err != nil {
			return catalogueLink{}, err
		}
		pivot.Right, err = c.makeNode(ctx, right)
		if err != nil {
			return catalogueLink{}, err
		}
		return c.makeNode(ctx, pivot)
	}
	return c.makeNode(ctx, node)
}

// CreateStoreCatalogue создаёт пустой каталог для ненулевого documentID
// в pages, соблюдая отмену ctx. Возвращает каталог после Sync либо ошибку
// аргументов/I/O; публикацию его ссылки в WAL выполняет вызывающий.
func CreateStoreCatalogue(ctx context.Context, pages *PageStore, documentID DocumentID) (*StoreCatalogue, error) {
	if ctx == nil || pages == nil || documentID == 0 {
		return nil, ErrInvalid
	}
	c := &StoreCatalogue{store: pages, document: documentID}
	return c.seal(ctx)
}

// seal добавляет голову каталога и подтверждает Sync; не публикует ссылку в журнале.
func (c *StoreCatalogue) seal(ctx context.Context) (*StoreCatalogue, error) {
	var payload [64]byte
	binary.LittleEndian.PutUint64(payload[:8], uint64(c.document))
	putCatalogueLink(payload[8:], c.tree)
	ref, err := c.store.appendPage(ctx, byte(CataloguePage), payload[:])
	if err != nil {
		return nil, err
	}
	if err = c.store.Sync(ctx); err != nil {
		return nil, err
	}
	c.ref = ref
	return c, nil
}

// LoadStoreCatalogue читает ref из pages под ctx и проверяет голову
// и верхний узел. Возвращает каталог либо ошибку аргументов, I/O или
// ErrCorruptPage; полная проверка всех узлов выполняется Walk.
func LoadStoreCatalogue(ctx context.Context, pages *PageStore, ref PageRef) (*StoreCatalogue, error) {
	if ctx == nil || pages == nil {
		return nil, ErrInvalid
	}
	page, err := pages.readPage(ctx, ref, byte(CataloguePage))
	if err != nil {
		return nil, err
	}
	if !catalogueZero(page[74:pageBodyEnd]) {
		return nil, ErrCorruptPage
	}
	c := &StoreCatalogue{store: pages, ref: ref, document: DocumentID(binary.LittleEndian.Uint64(page[16:24])), tree: getCatalogueLink(page[24:80])}
	if c.document == 0 || !validCatalogueLink(c.tree) || c.tree.Ref.ID >= ref.ID {
		return nil, ErrCorruptPage
	}
	if c.tree.Ref.ID != 0 {
		if _, err = c.node(ctx, c.tree); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// Put добавляет проверенный seal из того же PageStore под ctx. Возвращает
// новый синхронизированный каталог; повтор той же пары и seal возвращает c.
// Другая seal для занятой пары даёт ErrStale, ошибки I/O не меняют c.
func (c *StoreCatalogue) Put(ctx context.Context, seal PageRef) (*StoreCatalogue, error) {
	if c == nil || c.store == nil || c.document == 0 || ctx == nil {
		return nil, ErrInvalid
	}
	descriptor, err := LoadStoreDescriptor(ctx, c.store, seal)
	if err != nil {
		return nil, err
	}
	var insert func(catalogueLink) (catalogueLink, error)
	insert = func(link catalogueLink) (catalogueLink, error) {
		if err := ctx.Err(); err != nil {
			return catalogueLink{}, err
		}
		if link.Ref.ID == 0 {
			return c.makeNode(ctx, catalogueNode{ID: descriptor.ID, Generation: descriptor.Generation, Seal: seal})
		}
		node, err := c.node(ctx, link)
		if err != nil {
			return catalogueLink{}, err
		}
		switch catalogueCompare(descriptor.ID, descriptor.Generation, node.ID, node.Generation) {
		case 0:
			if node.Seal != seal {
				return catalogueLink{}, ErrStale
			}
			return link, nil
		case -1:
			before := node.Left
			node.Left, err = insert(node.Left)
			if err == nil && node.Left == before {
				return link, nil
			}
		default:
			before := node.Right
			node.Right, err = insert(node.Right)
			if err == nil && node.Right == before {
				return link, nil
			}
		}
		if err != nil {
			return catalogueLink{}, err
		}
		return c.balance(ctx, node)
	}
	tree, err := insert(c.tree)
	if err != nil {
		return nil, err
	}
	if tree == c.tree {
		return c, nil
	}
	return (&StoreCatalogue{store: c.store, document: c.document, tree: tree}).seal(ctx)
}

// Lookup ищет пару id/generation в c под ctx за O(log S). Возвращает
// проверенный StoreDescriptor либо ErrStoreNotFound, ошибку аргументов,
// I/O или повреждения; полный hash raw файла здесь не читается.
func (c *StoreCatalogue) Lookup(ctx context.Context, id, generation uint64) (StoreDescriptor, error) {
	if c == nil || c.store == nil || c.document == 0 || ctx == nil || id == 0 || generation == 0 {
		return StoreDescriptor{}, ErrInvalid
	}
	link := c.tree
	for link.Ref.ID != 0 {
		if err := ctx.Err(); err != nil {
			return StoreDescriptor{}, err
		}
		node, err := c.node(ctx, link)
		if err != nil {
			return StoreDescriptor{}, err
		}
		switch catalogueCompare(id, generation, node.ID, node.Generation) {
		case 0:
			descriptor, err := LoadStoreDescriptor(ctx, c.store, node.Seal)
			if err != nil {
				return StoreDescriptor{}, err
			}
			if descriptor.ID != id || descriptor.Generation != generation {
				return StoreDescriptor{}, ErrCorruptPage
			}
			return descriptor, nil
		case -1:
			link = node.Left
		default:
			link = node.Right
		}
	}
	return StoreDescriptor{}, ErrStoreNotFound
}

// ResolvePiece находит store для piece под ctx и сверяет длину, кодировку
// и вид. Возвращает descriptor либо ErrInvalid/ErrStale/ErrStoreNotFound
// или ошибку чтения; ownership raw файла остаётся у вызывающего.
func (c *StoreCatalogue) ResolvePiece(ctx context.Context, piece Piece) (StoreDescriptor, error) {
	if piece.validate() != nil {
		return StoreDescriptor{}, ErrInvalid
	}
	descriptor, err := c.Lookup(ctx, piece.StoreID, piece.Generation)
	if err != nil {
		return StoreDescriptor{}, err
	}
	if descriptor.Bytes != piece.StoreBytes || descriptor.Encoding != piece.Encoding || descriptor.Kind != piece.Kind {
		return StoreDescriptor{}, ErrStale
	}
	return descriptor, nil
}

// Walk проверяет порядок всего индекса и отдаёт descriptors потоком. Высота ≤93,
// кэш общий ограниченный PageStore; RAM перечень stores не создаётся.
func (c *StoreCatalogue) Walk(ctx context.Context, visit func(StoreDescriptor) error) error {
	if c == nil || c.store == nil || c.document == 0 || ctx == nil || visit == nil {
		return ErrInvalid
	}
	var previousID, previousGeneration, seen uint64
	var walk func(catalogueLink) error
	walk = func(link catalogueLink) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if link.Ref.ID == 0 {
			return nil
		}
		node, err := c.node(ctx, link)
		if err != nil {
			return err
		}
		if err = walk(node.Left); err != nil {
			return err
		}
		if previousID != 0 && catalogueCompare(previousID, previousGeneration, node.ID, node.Generation) >= 0 {
			return ErrCorruptPage
		}
		descriptor, err := LoadStoreDescriptor(ctx, c.store, node.Seal)
		if err != nil {
			return err
		}
		if descriptor.ID != node.ID || descriptor.Generation != node.Generation {
			return ErrCorruptPage
		}
		if err = visit(descriptor); err != nil {
			return err
		}
		previousID, previousGeneration = node.ID, node.Generation
		seen++
		return walk(node.Right)
	}
	if err := walk(c.tree); err != nil {
		return err
	}
	if seen != c.tree.Count {
		return ErrCorruptPage
	}
	return nil
}
