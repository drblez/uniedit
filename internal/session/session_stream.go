package session

import (
	"context"
	"encoding/binary"
	"math"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// SessionPreferencesField — tag фиксированных настроек одного буфера.
const SessionPreferencesField uint32 = 3

// BufferPreferences задаёт TabWidth/IndentWidth в колонках, UseTabs,
// WordWrap, ShowWhitespace, Highlight и пользовательский запрет ReadOnly.
// Настройки независимы от текста, dirty и общей истории.
type BufferPreferences struct {
	TabWidth, IndentWidth                                  uint32
	UseTabs, WordWrap, ShowWhitespace, Highlight, ReadOnly bool
}

// Validate проверяет положительные signed-int ширины p; возвращает
// ErrInvalid при нуле/переполнении, иначе nil.
func (p BufferPreferences) Validate() error {
	// Scintilla принимает эти величины через положительный signed int.
	if p.TabWidth == 0 || p.IndentWidth == 0 || p.TabWidth > math.MaxInt32 || p.IndentWidth > math.MaxInt32 {
		return document.ErrInvalid
	}
	return nil
}

// EncodeBufferPreferences кодирует проверенные p в 32 байта schema 1
// с нулевым резервом. Возвращает массив либо ErrInvalid для неверной ширины.
func EncodeBufferPreferences(p BufferPreferences) (out [32]byte, failure error) {
	if err := p.Validate(); err != nil {
		return out, err
	}
	binary.LittleEndian.PutUint16(out[:2], 1)
	for i, value := range []bool{p.UseTabs, p.WordWrap, p.ShowWhitespace, p.Highlight, p.ReadOnly} {
		if value {
			out[2] |= 1 << i
		}
	}
	binary.LittleEndian.PutUint32(out[4:8], p.TabWidth)
	binary.LittleEndian.PutUint32(out[8:12], p.IndentWidth)
	return out, nil
}

// DecodeBufferPreferences проверяет длину data, схему, биты и ширины.
// Возвращает BufferPreferences либо ErrManifestCorrupt/ErrInvalid; data не удерживает.
func DecodeBufferPreferences(data []byte) (BufferPreferences, error) {
	if len(data) != 32 || binary.LittleEndian.Uint16(data[:2]) != 1 || data[2]&^byte(31) != 0 || data[3] != 0 || !allZero(data[12:]) {
		return BufferPreferences{}, ErrManifestCorrupt
	}
	p := BufferPreferences{TabWidth: binary.LittleEndian.Uint32(data[4:8]), IndentWidth: binary.LittleEndian.Uint32(data[8:12]), UseTabs: data[2]&1 != 0, WordWrap: data[2]&2 != 0, ShowWhitespace: data[2]&4 != 0, Highlight: data[2]&8 != 0, ReadOnly: data[2]&16 != 0}
	return p, p.Validate()
}

// SessionSink резервирует фактический ресурс в Begin/Field. Все chunks до Commit
// принадлежат draft: нет RAM списка документов, пути/unknown fields идут на диск.
// Ошибка одного элемента вызывает Reject и не мешает следующему. Commit error
// обозначает неизвестный исход публикации элемента; ReadSession его не повторяет.
type SessionSink interface {
	BeginDocument(context.Context, uint64) error
	Field(context.Context, uint32, uint64, []byte, bool) error
	CommitDocument(context.Context, SessionDocument, BufferPreferences) error
	RejectDocument(context.Context, uint64, error) error
}

// SessionValidator проверяет SessionDocument и BufferPreferences под ctx
// до Commit потребителя. Возвращает причину отказа либо nil; текст не изменяет.
type SessionValidator func(context.Context, SessionDocument, BufferPreferences) error

// sessionReader собирает только фиксированные state/preferences, проверяет UTF-8 путь потоково и пересылает opaque поля.
type sessionReader struct {
	sink                              SessionSink
	validate                          SessionValidator
	id                                uint64
	state                             [512]byte
	preferences                       [32]byte
	stateBytes, preferenceBytes       uint64
	hasState, hasPreferences, hasPath bool
	pathBytes                         uint64
	tail                              [utf8.UTFMax]byte
	used                              int
	decoded                           SessionDocument
	prefs                             BufferPreferences
}

// BeginDocument сбрасывает staging r для id и передаёт начало sink под ctx.
// Возвращает ошибку sink; прежний staging не публикуется.
func (r *sessionReader) BeginDocument(ctx context.Context, id uint64) error {
	*r = sessionReader{sink: r.sink, validate: r.validate, id: id}
	return r.sink.BeginDocument(ctx, id)
}

// path проверяет UTF-8/NUL на границах произвольных chunks с carry до четырёх байтов.
func (r *sessionReader) path(data []byte, last bool) error {
	for _, value := range data {
		if value == 0 || r.used == len(r.tail) {
			return source.ErrInvalidPath
		}
		r.tail[r.used] = value
		r.used++
		if utf8.FullRune(r.tail[:r.used]) {
			value, size := utf8.DecodeRune(r.tail[:r.used])
			if value == utf8.RuneError && size == 1 || size != r.used {
				return source.ErrInvalidPath
			}
			r.used = 0
		}
	}
	if last && r.used != 0 {
		return source.ErrInvalidPath
	}
	return nil
}

// Field проверяет tag/offset/data/last под ctx, сохраняя только фиксированные
// поля и пересылая borrowed chunk sink. Возвращает ошибку формата/пути/sink.
func (r *sessionReader) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	switch tag {
	case SessionStateField:
		if offset != r.stateBytes || offset > 512 || uint64(len(data)) > 512-offset {
			return ErrManifestCorrupt
		}
		copy(r.state[offset:], data)
		r.stateBytes += uint64(len(data))
		if last {
			r.hasState = true
			if r.stateBytes != 512 {
				return ErrManifestCorrupt
			}
		}
	case SessionPreferencesField:
		if offset != r.preferenceBytes || offset > 32 || uint64(len(data)) > 32-offset {
			return ErrManifestCorrupt
		}
		copy(r.preferences[offset:], data)
		r.preferenceBytes += uint64(len(data))
		if last {
			r.hasPreferences = true
			if r.preferenceBytes != 32 {
				return ErrManifestCorrupt
			}
		}
	case SessionSourcePathField:
		if err := r.path(data, last); err != nil {
			return err
		}
		r.pathBytes += uint64(len(data))
		r.hasPath = true
	}
	return r.sink.Field(ctx, tag, offset, data, last)
}

// ValidateDocument сверяет id с собранными полями r под ctx и вызывает
// внешний validator. Возвращает ошибку формата/validator, сохраняя draft.
func (r *sessionReader) ValidateDocument(ctx context.Context, id uint64) error {
	if id != r.id || !r.hasState || !r.hasPreferences {
		return ErrManifestCorrupt
	}
	state, err := DecodeSessionDocument(r.state[:])
	if err != nil {
		return err
	}
	prefs, err := DecodeBufferPreferences(r.preferences[:])
	if err != nil {
		return err
	}
	if uint64(state.Document.ID) != id || state.Document.SourceID != 0 && (!r.hasPath || r.pathBytes == 0) || state.Document.SourceID == 0 && r.hasPath {
		return ErrManifestCorrupt
	}
	if r.validate != nil {
		if err = r.validate(ctx, state, prefs); err != nil {
			return err
		}
	}
	r.decoded = state
	r.prefs = prefs
	return nil
}

// CommitDocument передаёт ранее проверенные state/preferences r в sink
// под ctx; id уже проверен. Возвращает исход публикации sink без повтора.
func (r *sessionReader) CommitDocument(ctx context.Context, id uint64) error {
	return r.sink.CommitDocument(ctx, r.decoded, r.prefs)
}

// RejectDocument передаёт id и cause в sink под ctx и возвращает его
// ошибку; отклонённый staging нельзя публиковать.
func (r *sessionReader) RejectDocument(ctx context.Context, id uint64, cause error) error {
	return r.sink.RejectDocument(ctx, id, cause)
}

// ReadSession читает backend под ctx через проверенный manifest reader.
// sink получает потоковые draft поля, validate при наличии проверяет фиксированное
// состояние до Commit. Возвращает ManifestResult и ошибку схемы/порчи/I/O
// либо sink/validator; Complete и Uncertain нужно учитывать даже при partial result.
func ReadSession(ctx context.Context, backend document.PageBackend, sink SessionSink, validate SessionValidator) (ManifestResult, error) {
	if sink == nil {
		return ManifestResult{}, document.ErrInvalid
	}
	return ReadManifest(ctx, backend, &sessionReader{sink: sink, validate: validate})
}

// ValidateSessionRoot применяется после replay: metadata/catalogue уже прошли
// полный GraphVerifier и raw SHA. Здесь сверяются сохранённые головы и логические
// позиции, включая границы Unicode; пользовательский source файл не открывается.
func ValidateSessionRoot(ctx context.Context, state SessionDocument, pages *document.PageStore, open StoreOpener) error {
	if ctx == nil || pages == nil || open == nil || state.Validate() != nil || state.SourceRoot {
		return document.ErrInvalid
	}
	root, err := document.LoadRoot(ctx, pages, state.Root)
	if err != nil {
		return err
	}
	history, err := document.LoadHistory(ctx, pages, state.History)
	if err != nil {
		return err
	}
	h := history.Snapshot()
	if h.ID != state.Document.HistoryID || h.Root != state.Root || h.Revision != state.Document.Revision || h.DurableSeq != state.DurableSequence || root.Format() != state.Document.Format {
		return ErrManifestCorrupt
	}
	saved, err := document.LoadRoot(ctx, pages, state.SavedRoot)
	if err != nil {
		return err
	}
	if saved.Format() != state.SavedFormat {
		return ErrManifestCorrupt
	}
	catalogue, err := document.LoadStoreCatalogue(ctx, pages, state.Catalogue)
	if err != nil {
		return err
	}
	if catalogue.DocumentID() != state.Document.ID {
		return ErrManifestCorrupt
	}
	resolver := CatalogueResolver{Pages: pages, Catalogue: catalogue, Open: open}
	provenance, err := document.NewProvenance(root)
	if err != nil {
		return err
	}
	boundary := func(ctx context.Context, piece document.Piece, offset uint64) error {
		return resolver.WithPiece(ctx, piece, func(store *document.ImmutableStore) error {
			return source.CheckPieceBoundary(ctx, store, piece, offset)
		})
	}
	for _, position := range []document.DocPosition{state.View.Cursor, state.View.Viewport} {
		if err = provenance.CheckRange(ctx, document.DocRange{Start: position, End: position}, boundary); err != nil {
			return err
		}
	}
	if state.View.Selection.Active {
		return provenance.CheckRange(ctx, state.View.Selection.Range, boundary)
	}
	return nil
}
