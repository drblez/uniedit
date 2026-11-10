package view

import (
	"context"
	"errors"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// MaxPageBytes=4 МиБ ограничивает рабочую проекцию, MaxFragmentBytes=64 КиБ
// горизонтальный фрагмент. fragmentOverhead=384 и pageOverhead=1024 bytes
// заранее учитывают metadata, не ограничивая размер строки/документа.
const (
	MaxPageBytes     = 4 << 20
	MaxFragmentBytes = 64 << 10
	fragmentOverhead = 384
	pageOverhead     = 1024
)

// ErrPageFull — экранная страница заполнена.
var ErrPageFull = errors.New("экранная страница заполнена")

// ViewportRequest задаёт DocumentID/RootID/Revision/WindowGeneration binding,
// исходный Start и PageBytes/FragmentBytes RAM порций. PageBytes включает
// заранее зарезервированные metadata; Validate проверяет границы/неизвестность.
type ViewportRequest struct {
	DocumentID               document.DocumentID
	RootID                   document.RootID
	Revision                 document.Revision
	WindowGeneration         uint64
	Start                    document.DocPosition
	PageBytes, FragmentBytes uint32
}

// Validate проверяет request IDs/Start binding, PageBytes в допустимом
// metadata-aware диапазоне до 4 МиБ и FragmentBytes 4..64 КиБ. Возвращает
// document.ErrInvalid либо nil, не выполняя чтения/выделения полного файла.
func (r ViewportRequest) Validate() error {
	if r.DocumentID == 0 || r.RootID == 0 || r.Revision == 0 || r.WindowGeneration == 0 || r.Start.Validate() != nil || r.Start.RootID != r.RootID || r.PageBytes < pageOverhead+2*fragmentOverhead+4 || r.PageBytes > MaxPageBytes || r.FragmentBytes < 4 || r.FragmentBytes > MaxFragmentBytes {
		return document.ErrInvalid
	}
	return nil
}

// LineReference содержит исходный Number с явным Known и logical Start строки.
// Неизвестный номер не подменяется порядком строки в native окне.
type LineReference struct {
	Number document.Count
	Start  document.DocPosition
}

// Fragment владеет UTF-8 Text одной bounded части строки. Range/Encoding
// связывают её с raw source, OriginalLine — исходный номер/начало.
// ContinuesBefore/After отмечают горизонтальные части, Synthetic не адресует
// редактируемый source и проверяется WindowMap отдельно.
type Fragment struct {
	Text                                       []byte
	Range                                      document.DocRange
	Encoding                                   document.Encoding
	OriginalLine                               LineReference
	ContinuesBefore, ContinuesAfter, Synthetic bool
}

// ViewportPage владеет bounded Fragments и WindowMap одного DocumentID/
// Revision/WindowGeneration. Bytes включает учтённые text/metadata, More
// означает продолжение за страницей, не неполноту логического документа.
type ViewportPage struct {
	DocumentID       document.DocumentID
	Revision         document.Revision
	WindowGeneration uint64
	Fragments        []Fragment
	WindowMap        document.WindowMap
	Bytes            uint64
	More             bool
}

// rawTextBytes checked-арифметикой считает raw длину проекции text в source
// encoding. Ширина берётся по единицам source.NextUnit, потому что недопустимая
// единица (байт UTF-8 или legacy, тройка UTF-16) занимает в источнике не столько
// байтов, сколько символ U+FFFD.
func rawTextBytes(text []byte, encoding document.Encoding) (uint64, error) {
	var size uint64
	for len(text) > 0 {
		n, value, err := source.NextUnit(encoding, text, true)
		if err != nil {
			return 0, err
		}
		size, err = document.Add64(size, value)
		if err != nil {
			return 0, err
		}
		text = text[n:]
	}
	return size, nil
}

// validate проверяет лимит, source Range/Encoding/исходную строку и полный EOL
// лишь в конце фрагмента; synthetic источник не выдумывается. Text — проекция
// и может содержать недопустимые в UTF-8 байты, поэтому его соответствие
// исходным байтам проверяет rawTextBytes, а не utf8.Valid.
func (f Fragment) validate(root document.RootID, limit uint32) error {
	if len(f.Text) == 0 || len(f.Text) > int(limit) || f.OriginalLine.Number.Validate() != nil || f.OriginalLine.Number.Known && f.OriginalLine.Number.Value == 0 {
		return document.ErrInvalid
	}
	if f.Synthetic {
		return nil
	}
	if f.Range.Validate() != nil || f.Range.Start.RootID != root || f.Range.Start.PieceID != f.Range.End.PieceID {
		return document.ErrInvalid
	}
	if f.OriginalLine.Number.Known && (f.OriginalLine.Start.Validate() != nil || f.OriginalLine.Start.RootID != root) {
		return document.ErrInvalid
	}
	size, err := rawTextBytes(f.Text, f.Encoding)
	if err != nil {
		return err
	}
	end, err := document.Add64(f.Range.Start.Offset, size)
	if err != nil || end != f.Range.End.Offset {
		return document.ErrInvalid
	}
	for i, b := range f.Text {
		if b == '\r' && i != len(f.Text)-1 && !(i == len(f.Text)-2 && f.Text[i+1] == '\n') || b == '\n' && i != len(f.Text)-1 {
			return document.ErrInvalid
		}
	}
	return nil
}

// PageBuilder последовательно заполняет page по неизменному request; finished
// запрещает повторный Add/Finish. Обе metadata ёмкости резервируются заранее.
type PageBuilder struct {
	request  ViewportRequest
	page     ViewportPage
	finished bool
}

// NewPageBuilder принимает checked request и возвращает builder с заранее
// допущенными metadata ёмкостями либо ошибку границ. Caller до вызова
// резервирует PageBytes и рабочие codec buffers; whole-root массив не создаётся.
func NewPageBuilder(request ViewportRequest) (*PageBuilder, error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	capacity := int((request.PageBytes - pageOverhead) / (2 * fragmentOverhead))
	// Метаданные заранее зарезервированы: рост Go-срезов не увеличивает peak.
	return &PageBuilder{request: request, page: ViewportPage{DocumentID: request.DocumentID, Revision: request.Revision, WindowGeneration: request.WindowGeneration, Bytes: pageOverhead + uint64(capacity)*fragmentOverhead, Fragments: make([]Fragment, 0, capacity), WindowMap: document.WindowMap{RootID: request.RootID, Revision: request.Revision, Generation: request.WindowGeneration, EmptyAnchor: request.Start, Segments: make([]document.WindowSegment, 0, capacity)}}}, nil
}

// Remaining возвращает оставшиеся text bytes в исходном PageBytes бюджете
// с учётом уже зарезервированных metadata; это не число оставшихся source bytes.
func (b *PageBuilder) Remaining() uint32 { return uint32(uint64(b.request.PageBytes) - b.page.Bytes) }

// Add принимает fragment того же root и копирует его Text в owned страницу.
// Возвращает invalid/ErrPageFull либо nil с новым WindowMap segment.
// При заполнении caller завершает страницу с More, не усекает документ
// и не объявляет truncated логический результат успешным.
func (b *PageBuilder) Add(fragment Fragment) error {
	if b.finished {
		return document.ErrInvalid
	}
	if err := fragment.validate(b.request.RootID, b.request.FragmentBytes); err != nil {
		return err
	}
	needed := uint64(len(fragment.Text))
	if needed > uint64(b.Remaining()) || len(b.page.Fragments) == cap(b.page.Fragments) {
		return ErrPageFull
	}
	fragment.Text = append([]byte(nil), fragment.Text...)
	start := b.page.WindowMap.Length
	b.page.WindowMap.Length += uint64(len(fragment.Text))
	b.page.WindowMap.EmptyAnchor = document.DocPosition{}
	b.page.WindowMap.Segments = append(b.page.WindowMap.Segments, document.WindowSegment{LocalStart: start, LocalEnd: b.page.WindowMap.Length, Range: fragment.Range, Synthetic: fragment.Synthetic})
	b.page.Fragments = append(b.page.Fragments, fragment)
	b.page.Bytes += needed
	return nil
}

// Finish принимает more наличия продолжения и возвращает owned проверенную
// ViewportPage либо ошибку WindowMap/повторного завершения. После успеха
// builder закрыт, дальнейшие Add/Finish запрещены, root текст не меняется.
func (b *PageBuilder) Finish(more bool) (ViewportPage, error) {
	if b.finished {
		return ViewportPage{}, document.ErrInvalid
	}
	if err := b.page.WindowMap.Validate(); err != nil {
		return ViewportPage{}, err
	}
	b.page.More = more
	b.finished = true
	return b.page, nil
}

// FragmentSource не владеет видимым текстом: это потребитель потокового
// root/source чтения. Он соблюдает запрошенную порцию и подтверждает EOF явно.
type FragmentSource interface {
	Next(context.Context, uint32) (Fragment, bool, error)
}

// BuildViewport принимает ctx, checked request и заимствованный source
// последовательных fragments. Возвращает bounded owned страницу либо ошибку
// чтения/codec/схемы/отмены. ErrPageFull завершает окно с More=true, EOF — false;
// вся логическая область и история не ограничиваются размером окна.
func BuildViewport(ctx context.Context, request ViewportRequest, source FragmentSource) (ViewportPage, error) {
	if ctx == nil || source == nil {
		return ViewportPage{}, document.ErrInvalid
	}
	builder, err := NewPageBuilder(request)
	if err != nil {
		return ViewportPage{}, err
	}
	for {
		if err = ctx.Err(); err != nil {
			return ViewportPage{}, err
		}
		if builder.Remaining() < 4 || len(builder.page.Fragments) == cap(builder.page.Fragments) {
			return builder.Finish(true)
		}
		limit := min(request.FragmentBytes, builder.Remaining())
		fragment, ok, err := source.Next(ctx, limit)
		if errors.Is(err, ErrPageFull) {
			return builder.Finish(true)
		}
		if err != nil {
			return ViewportPage{}, err
		}
		if !ok {
			return builder.Finish(false)
		}
		if uint32(len(fragment.Text)) > limit {
			return ViewportPage{}, document.ErrInvalid
		}
		if err = builder.Add(fragment); err != nil {
			return ViewportPage{}, err
		}
	}
}

// Position переводит native UTF-8 offset через данные только этой страницы.
// Стоимость ≤64 КиБ: raw длина Unicode-символа зависит от исходной кодировки.
func (p *ViewportPage) Position(offset uint64, revision document.Revision, generation uint64) (document.DocPosition, error) {
	segment, err := p.WindowMap.Segment(offset, revision, generation)
	if err != nil {
		return document.DocPosition{}, err
	}
	if len(p.Fragments) == 0 {
		return p.WindowMap.EmptyAnchor, nil
	}
	var fragment *Fragment
	for i, entry := range p.WindowMap.Segments {
		if entry.LocalStart == segment.LocalStart {
			if i >= len(p.Fragments) {
				return document.DocPosition{}, document.ErrInvalid
			}
			fragment = &p.Fragments[i]
			break
		}
	}
	if fragment == nil {
		return document.DocPosition{}, document.ErrInvalid
	}
	within := offset - segment.LocalStart
	if within > uint64(len(fragment.Text)) {
		return document.DocPosition{}, document.ErrInvalid
	}
	// Позиция внутри единицы проекции (символа или тройки UTF-16, которую native
	// адресует побайтно) не имеет raw-координаты; вызывающий привязывает её сам.
	if source.UnitBoundary(fragment.Encoding, fragment.Text, int(within)) != int(within) {
		return document.DocPosition{}, source.ErrInvalidEncoding
	}
	raw, err := rawTextBytes(fragment.Text[:within], fragment.Encoding)
	if err != nil {
		return document.DocPosition{}, err
	}
	position := fragment.Range.Start
	position.Offset, err = document.Add64(position.Offset, raw)
	return position, err
}

// Range проверяет и внутренние synthetic segments, а не только две крайние точки.
func (p *ViewportPage) Range(start, end uint64, revision document.Revision, generation uint64) (document.DocRange, error) {
	if p == nil || start > end {
		return document.DocRange{}, document.ErrInvalid
	}
	for _, segment := range p.WindowMap.Segments {
		if segment.Synthetic && segment.LocalStart < end && segment.LocalEnd > start {
			return document.DocRange{}, document.ErrSynthetic
		}
	}
	a, err := p.Position(start, revision, generation)
	if err != nil {
		return document.DocRange{}, err
	}
	b, err := p.Position(end, revision, generation)
	if err != nil {
		return document.DocRange{}, err
	}
	return document.DocRange{Start: a, End: b}, nil
}

// PositionUTF16 принимает fragmentIndex с нуля, units UTF-16 от начала
// фрагмента и точные revision/generation страницы. Возвращает logical position
// либо stale/invalid/unmapped ошибку; середина surrogate pair и выход за
// фрагмент запрещены. Не читает весь файл, использует bounded text/WindowMap.
func (p *ViewportPage) PositionUTF16(fragmentIndex int, units uint64, revision document.Revision, generation uint64) (document.DocPosition, error) {
	if revision != p.Revision || generation != p.WindowGeneration {
		return document.DocPosition{}, document.ErrStale
	}
	if fragmentIndex < 0 || fragmentIndex >= len(p.Fragments) || fragmentIndex >= len(p.WindowMap.Segments) {
		return document.DocPosition{}, document.ErrInvalid
	}
	fragment := p.Fragments[fragmentIndex]
	offset := uint64(0)
	consumed := uint64(0)
	for offset < uint64(len(fragment.Text)) && consumed < units {
		r, size := utf8.DecodeRune(fragment.Text[offset:])
		step := uint64(1)
		if r > 0xffff {
			step = 2
		}
		if step > units-consumed {
			return document.DocPosition{}, document.ErrInvalid
		}
		consumed += step
		offset += uint64(size)
	}
	if consumed != units {
		return document.DocPosition{}, document.ErrInvalid
	}
	if offset == uint64(len(fragment.Text)) && !fragment.Synthetic {
		if err := p.WindowMap.Validate(); err != nil {
			return document.DocPosition{}, err
		}
		return fragment.Range.End, nil
	}
	return p.Position(p.WindowMap.Segments[fragmentIndex].LocalStart+offset, revision, generation)
}
