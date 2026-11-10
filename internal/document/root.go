package document

import (
	"context"
	"encoding/binary"
)

// PieceKind различает диапазоны исходной базы (BasePiece=1) и добавленных
// immutable данных (AddPiece=2); ноль/неизвестные значения недопустимы.
type PieceKind uint8

// BasePiece адресует исходную защищённую базу; AddPiece — sealed store нового ввода.
const (
	BasePiece PieceKind = iota + 1
	AddPiece
)

// Piece ссылается на диапазон immutable store, а не содержит копию текста.
// PieceID в DocPosition — номер piece (от 1) в конкретном root, не глобальный ID.
type Piece struct {
	// StoreID/Generation идентифицируют store, StoreBytes — полный размер в байтах;
	// Start/Length задают непустой диапазон байтов внутри этого store.
	StoreID, Generation, StoreBytes, Start, Length uint64
	// Encoding задаёт декодирование диапазона; Kind указывает происхождение store.
	Encoding Encoding
	Kind     PieceKind
	// UTF8Bytes/LineBreaks — точные либо неизвестные декодированные counts диапазона.
	UTF8Bytes, LineBreaks Count
}

// validate проверяет границы immutable store, кодировку, counts и чётность UTF-16.
func (p Piece) validate() error {
	if p.StoreID == 0 || p.Generation == 0 || p.Length == 0 || p.Start > p.StoreBytes || p.Length > p.StoreBytes-p.Start ||
		(p.Kind != BasePiece && p.Kind != AddPiece) || encodingByte(p.Encoding) == 0 || p.UTF8Bytes.Validate() != nil || p.LineBreaks.Validate() != nil {
		return ErrInvalid
	}
	// Нечётный последний байт UTF-16 бывает только в конце данных, поэтому
	// нечётная длина допустима лишь у куска, доходящего до конца хранилища.
	if (p.Encoding == UTF16LE || p.Encoding == UTF16BE) && (p.Start%2 != 0 || p.Length%2 != 0 && p.Start+p.Length != p.StoreBytes) {
		return ErrInvalid
	}
	return nil
}

// encodingByte кодирует поддержанную Encoding числом 1..7; неизвестная даёт ноль.
func encodingByte(e Encoding) byte {
	switch e {
	case UTF8:
		return 1
	case UTF16LE:
		return 2
	case UTF16BE:
		return 3
	case CP1251:
		return 4
	case CP1252:
		return 5
	case KOI8R:
		return 6
	case CP866:
		return 7
	}
	return 0
}

// byteEncoding переводит код страницы 1..7 в Encoding, неизвестный — в пустую строку.
func byteEncoding(e byte) Encoding {
	switch e {
	case 1:
		return UTF8
	case 2:
		return UTF16LE
	case 3:
		return UTF16BE
	case 4:
		return CP1251
	case 5:
		return CP1252
	case 6:
		return KOI8R
	case 7:
		return CP866
	}
	return ""
}

// eolByte кодирует LF/CRLF/CR числами 1/2/3, неизвестный EOL — нулём.
func eolByte(e EOL) byte {
	switch e {
	case LF:
		return 1
	case CRLF:
		return 2
	case CR:
		return 3
	}
	return 0
}

// byteEOL декодирует 1/2/3 в LF/CRLF/CR, неизвестный код — в пустую строку.
func byteEOL(e byte) EOL {
	switch e {
	case 1:
		return LF
	case 2:
		return CRLF
	case 3:
		return CR
	}
	return ""
}

// treeLink хранит сильный Ref поддерева, Pieces/Bytes суммарного хранилища,
// UTF8/Lines декодированные counts и AVL Height≤93; emptyLink каноничен.
type treeLink struct {
	Ref           PageRef
	Pieces, Bytes uint64
	UTF8, Lines   Count
	Height        uint16
}

// treeNode связывает Left/Right immutable поддеревья и один центральный Piece.
type treeNode struct {
	Left, Right treeLink
	Piece       Piece
}

// RootStats — O(1) сводка: Pieces — число диапазонов, StoredBytes — сумма
// исходных байтов, UTF8Bytes/LineBreaks — counts с Known, Height — высота AVL.
// Число переводов строк не заменяет число логических строк пустого документа.
type RootStats struct {
	Pieces, StoredBytes   uint64
	UTF8Bytes, LineBreaks Count
	Height                uint16
}

// Root — immutable дерево pieces одной revision/format на заимствованном store.
// ref содержит ID/checksum header, tree — агрегаты/ссылки AVL. Методы чтения
// не меняют root; Splice возвращает новый root, прежний остаётся для Undo/pins.
type Root struct {
	store    *PageStore
	ref      PageRef
	tree     treeLink
	revision Revision
	format   Format
}

// PieceStream задаёт ровно Count последовательных pieces через Next(ctx).
// Next возвращает значение Piece либо ошибку, не изменяет прежние pieces;
// ctx передаёт отмену. Для Count=0 Next может быть nil, все данные не собираются.
type PieceStream struct {
	Count uint64
	Next  func(context.Context) (Piece, error)
}

// BoundaryCheck проверяет границу Unicode символа: ctx — отмена/I/O, Piece —
// заимствованное описание store, uint64 — байтовое смещение внутри piece.
// nil ошибка подтверждает границу, ошибка запрещает Splice; сам текст не меняется.
type BoundaryCheck func(context.Context, Piece, uint64) error

// ID возвращает immutable RootID страницы r; после создания root не меняется.
func (r *Root) ID() RootID { return RootID(r.ref.ID) }

// Reference возвращает сильную PageRef с checksum корневой страницы r.
// Хранение ссылки не заменяет pin и удержание физического PageStore owner.
func (r *Root) Reference() PageRef { return r.ref }

// Format возвращает копию кодировки/BOM/InsertionEOL immutable root.
// Формат не зависит от текущей native проекции и не изменяет stored bytes.
func (r *Root) Format() Format { return r.format }

// Stats возвращает O(1) агрегаты Pieces/StoredBytes/UTF8Bytes/LineBreaks/Height.
// Неизвестные декодированные counts остаются Known=false, а не выдумываются.
func (r *Root) Stats() RootStats {
	return RootStats{r.tree.Pieces, r.tree.Bytes, r.tree.UTF8, r.tree.Lines, r.tree.Height}
}

// emptyLink создаёт каноническое пустое поддерево с известными нулевыми counts.
func emptyLink() treeLink { return treeLink{UTF8: Count{Known: true}, Lines: Count{Known: true}} }

// putCount кодирует Count в девять байтов dst; caller даёт нулевой reserved buffer.
func putCount(dst []byte, c Count) {
	binary.LittleEndian.PutUint64(dst[:8], c.Value)
	if c.Known {
		dst[8] = 1
	}
}

// getCount читает Count из девяти байтов src; инвариант Known проверяет caller.
func getCount(src []byte) Count {
	return Count{Known: src[8] == 1, Value: binary.LittleEndian.Uint64(src[:8])}
}

// putLink кодирует агрегаты и checksum treeLink в 80 байтов dst little-endian.
func putLink(dst []byte, l treeLink) {
	binary.LittleEndian.PutUint64(dst[:8], l.Ref.ID)
	binary.LittleEndian.PutUint64(dst[8:16], l.Pieces)
	binary.LittleEndian.PutUint64(dst[16:24], l.Bytes)
	putCount(dst[24:33], l.UTF8)
	putCount(dst[33:42], l.Lines)
	binary.LittleEndian.PutUint16(dst[42:44], l.Height)
	copy(dst[48:80], l.Ref.Checksum[:])
}

// getLink декодирует 80 байтов src; структуру/ссылки проверяет validLink и node.
func getLink(src []byte) treeLink {
	l := treeLink{Pieces: binary.LittleEndian.Uint64(src[8:16]), Bytes: binary.LittleEndian.Uint64(src[16:24]), UTF8: getCount(src[24:33]), Lines: getCount(src[33:42]), Height: binary.LittleEndian.Uint16(src[42:44])}
	l.Ref.ID = binary.LittleEndian.Uint64(src[:8])
	copy(l.Ref.Checksum[:], src[48:80])
	return l
}

// putPiece кодирует piece metadata в 60 байтов dst без копирования текста store.
func putPiece(dst []byte, p Piece) {
	for i, v := range []uint64{p.StoreID, p.Generation, p.StoreBytes, p.Start, p.Length} {
		binary.LittleEndian.PutUint64(dst[i*8:i*8+8], v)
	}
	dst[40] = encodingByte(p.Encoding)
	dst[41] = byte(p.Kind)
	putCount(dst[42:51], p.UTF8Bytes)
	putCount(dst[51:60], p.LineBreaks)
}

// getPiece декодирует piece metadata из src; полноту/границы проверяет validate.
func getPiece(src []byte) Piece {
	return Piece{StoreID: binary.LittleEndian.Uint64(src[:8]), Generation: binary.LittleEndian.Uint64(src[8:16]), StoreBytes: binary.LittleEndian.Uint64(src[16:24]), Start: binary.LittleEndian.Uint64(src[24:32]), Length: binary.LittleEndian.Uint64(src[32:40]), Encoding: byteEncoding(src[40]), Kind: PieceKind(src[41]), UTF8Bytes: getCount(src[42:51]), LineBreaks: getCount(src[51:60])}
}

// validLink допускает канонический пустой link либо непустые checked counts/height≤93.
func validLink(l treeLink) bool {
	if l.Ref.ID == 0 {
		return l == emptyLink()
	}
	return l.Pieces != 0 && l.Height != 0 && l.Height <= 93 && l.UTF8.Validate() == nil && l.Lines.Validate() == nil
}

// Без декодированных краёв двух непустых диапазонов CR+LF может оказаться одним
// терминатором. Нулевой точный count доказывает отсутствие CR/LF в диапазоне;
// иначе положительные counts нельзя складывать как независимые строки.
func addLineCounts(left, right Count) (Count, error) {
	if left.Known && right.Known && left.Value != 0 && right.Value != 0 {
		return Count{}, nil
	}
	return left.Add(right)
}

// nodeSummary checked-арифметикой вычисляет объёмы/число pieces/height узла;
// границы CRLF не угадываются: addLineCounts сохраняет неизвестность.
func nodeSummary(n treeNode) (treeLink, error) {
	if !validLink(n.Left) || !validLink(n.Right) || n.Piece.validate() != nil {
		return treeLink{}, ErrCorruptPage
	}
	count, err := Add64(n.Left.Pieces, n.Right.Pieces)
	if err != nil {
		return treeLink{}, err
	}
	count, err = Add64(count, 1)
	if err != nil {
		return treeLink{}, err
	}
	bytes, err := Add64(n.Left.Bytes, n.Right.Bytes)
	if err != nil {
		return treeLink{}, err
	}
	bytes, err = Add64(bytes, n.Piece.Length)
	if err != nil {
		return treeLink{}, err
	}
	utf8, err := n.Left.UTF8.Add(n.Piece.UTF8Bytes)
	if err != nil {
		return treeLink{}, err
	}
	utf8, err = utf8.Add(n.Right.UTF8)
	if err != nil {
		return treeLink{}, err
	}
	lines, err := addLineCounts(n.Left.Lines, n.Piece.LineBreaks)
	if err != nil {
		return treeLink{}, err
	}
	lines, err = addLineCounts(lines, n.Right.Lines)
	if err != nil {
		return treeLink{}, err
	}
	return treeLink{Pieces: count, Bytes: bytes, UTF8: utf8, Lines: lines, Height: max(n.Left.Height, n.Right.Height) + 1}, nil
}

// node читает и проверяет узел, более ранние child refs и равенство его агрегатов link.
func (r *Root) node(ctx context.Context, l treeLink) (treeNode, error) {
	if !validLink(l) || l.Ref.ID == 0 {
		return treeNode{}, ErrCorruptPage
	}
	page, err := r.store.readPage(ctx, l.Ref, 1)
	if err != nil {
		return treeNode{}, err
	}
	n := treeNode{Left: getLink(page[16:96]), Right: getLink(page[96:176]), Piece: getPiece(page[176:240])}
	if n.Left.Ref.ID >= l.Ref.ID || n.Right.Ref.ID >= l.Ref.ID {
		return treeNode{}, ErrCorruptPage
	}
	summary, err := nodeSummary(n)
	if err != nil {
		return treeNode{}, err
	}
	summary.Ref = l.Ref
	if summary != l || int(n.Left.Height)-int(n.Right.Height) > 1 || int(n.Right.Height)-int(n.Left.Height) > 1 {
		return treeNode{}, ErrCorruptPage
	}
	return n, nil
}

// makeNode проверяет AVL баланс и дописывает immutable узел со сводными counts.
func (r *Root) makeNode(ctx context.Context, left treeLink, piece Piece, right treeLink) (treeLink, error) {
	n := treeNode{left, right, piece}
	summary, err := nodeSummary(n)
	if err != nil {
		return treeLink{}, err
	}
	if int(left.Height)-int(right.Height) > 1 || int(right.Height)-int(left.Height) > 1 {
		return treeLink{}, ErrInvalid
	}
	var payload [224]byte
	putLink(payload[:80], left)
	putLink(payload[80:160], right)
	putPiece(payload[160:], piece)
	summary.Ref, err = r.store.appendPage(ctx, 1, payload[:])
	return summary, err
}

// CreateRoot строит immutable сбалансированный root из input под ctx в store s.
// revision ненулевой, format валидный, input.Count задаёт точное число вызовов
// input.Next (nil допустим для пустого root). Возвращает Root после Sync либо
// ошибку параметров/потока/I/O/overflow; память O(log Count), metadata на диске.
// Переданные store и pieces заимствуются, публикацию в Document выполняет caller.
func CreateRoot(ctx context.Context, s *PageStore, revision Revision, format Format, input PieceStream) (*Root, error) {
	if ctx == nil || s == nil || revision == 0 || format.Validate() != nil || input.Count != 0 && input.Next == nil {
		return nil, ErrInvalid
	}
	r := &Root{store: s, revision: revision, format: format}
	tree, err := r.build(ctx, input.Count, input.Next)
	if err != nil {
		return nil, err
	}
	r.tree = tree
	return r.seal(ctx)
}

// build потребляет ровно count pieces по порядку и строит AVL без массива
// всех pieces: O(count) записей, O(log count) стек, ctx проверяется на каждом узле.
func (r *Root) build(ctx context.Context, count uint64, next func(context.Context) (Piece, error)) (treeLink, error) {
	if err := ctx.Err(); err != nil {
		return treeLink{}, err
	}
	if count == 0 {
		return emptyLink(), nil
	}
	left, err := r.build(ctx, count/2, next)
	if err != nil {
		return treeLink{}, err
	}
	piece, err := next(ctx)
	if err != nil {
		return treeLink{}, err
	}
	if err = piece.validate(); err != nil {
		return treeLink{}, err
	}
	right, err := r.build(ctx, count-count/2-1, next)
	if err != nil {
		return treeLink{}, err
	}
	return r.makeNode(ctx, left, piece, right)
}

// seal дописывает header root и Sync-ит store, назначая ref только после успеха.
func (r *Root) seal(ctx context.Context) (*Root, error) {
	var payload [96]byte
	binary.LittleEndian.PutUint64(payload[:8], uint64(r.revision))
	payload[8] = encodingByte(r.format.Encoding)
	payload[9] = eolByte(r.format.InsertionEOL)
	if r.format.BOM {
		payload[10] = 1
	}
	putLink(payload[16:96], r.tree)
	ref, err := r.store.appendPage(ctx, 2, payload[:])
	if err != nil {
		return nil, err
	}
	if err = r.store.Sync(ctx); err != nil {
		return nil, err
	}
	r.ref = ref
	return r, nil
}

// LoadRoot загружает immutable header ref из s под ctx и проверяет формат,
// revision, канонический link и верхний узел. Возвращает Root либо ошибку
// параметров/checksum/схемы/I/O; полный граф отдельно проверяет GraphVerifier.
// Store заимствуется; вызов не изменяет Document и не дописывает страницы.
func LoadRoot(ctx context.Context, s *PageStore, ref PageRef) (*Root, error) {
	if s == nil {
		return nil, ErrInvalid
	}
	page, err := s.readPage(ctx, ref, 2)
	if err != nil {
		return nil, err
	}
	r := &Root{store: s, ref: ref, revision: Revision(binary.LittleEndian.Uint64(page[16:24])), format: Format{Encoding: byteEncoding(page[24]), InsertionEOL: byteEOL(page[25]), BOM: page[26] == 1}, tree: getLink(page[32:112])}
	if r.revision == 0 || r.format.Validate() != nil || !validLink(r.tree) || r.tree.Ref.ID >= ref.ID {
		return nil, ErrCorruptPage
	}
	if r.tree.Ref.ID != 0 {
		if _, err = r.node(ctx, r.tree); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// PieceAt ищет piece для pos в текущем r под ctx за O(log Pieces) чтений.
// pos.RootID обязан совпасть, PieceID нумеруется с 1, Offset ≤Length piece.
// Возвращает копию Piece либо ErrStale/ErrInvalid/ошибку страницы/I/O;
// подтверждение границы Unicode символа выполняется отдельно.
func (r *Root) PieceAt(ctx context.Context, pos DocPosition) (Piece, error) {
	if pos.RootID != r.ID() {
		return Piece{}, ErrStale
	}
	if pos.PieceID == 0 || uint64(pos.PieceID) > r.tree.Pieces {
		return Piece{}, ErrInvalid
	}
	l := r.tree
	index := uint64(pos.PieceID)
	for l.Ref.ID != 0 {
		n, err := r.node(ctx, l)
		if err != nil {
			return Piece{}, err
		}
		if index <= n.Left.Pieces {
			l = n.Left
		} else if index == n.Left.Pieces+1 {
			if pos.Offset > n.Piece.Length {
				return Piece{}, ErrInvalid
			}
			return n.Piece, nil
		} else {
			index -= n.Left.Pieces + 1
			l = n.Right
		}
	}
	return Piece{}, ErrInvalid
}

// Walk вызывает visit по каждому Piece в исходном порядке под ctx.
// ctx/visit обязательны; Piece передаётся значением и не владеет текстом.
// Возвращает первую ошибку контекста/чтения/visit либо nil полного обхода.
// Работает за O(Pieces) с O(log Pieces) стеком, не материализует всё дерево.
func (r *Root) Walk(ctx context.Context, visit func(Piece) error) error {
	if ctx == nil || visit == nil {
		return ErrInvalid
	}
	var walk func(treeLink) error
	walk = func(l treeLink) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if l.Ref.ID == 0 {
			return nil
		}
		n, err := r.node(ctx, l)
		if err != nil {
			return err
		}
		if err = walk(n.Left); err != nil {
			return err
		}
		if err = visit(n.Piece); err != nil {
			return err
		}
		return walk(n.Right)
	}
	return walk(r.tree)
}
