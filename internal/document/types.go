// Package document задаёт единственные логические координаты и версии документа.
package document

import (
	"errors"
	"math"
)

var (
	// ErrInvalid — недопустимые метаданные документа.
	ErrInvalid = errors.New("недопустимые метаданные документа")
	// ErrOverflow — переполнение координаты или счётчика.
	ErrOverflow = errors.New("переполнение координаты или счётчика")
	// ErrStale — устаревшая версия документа или окна.
	ErrStale = errors.New("устаревшая версия документа или окна")
	// ErrSynthetic — искусственный экранный фрагмент не является текстом документа.
	ErrSynthetic = errors.New("искусственный экранный фрагмент не является текстом документа")
	// ErrReadOnly — документ доступен только для чтения.
	ErrReadOnly = errors.New("документ доступен только для чтения")
	// ErrUnknownAggregate требует потокового codec fallback, а не нулевой координаты.
	ErrUnknownAggregate = errors.New("агрегат UTF-8 диапазона ещё не известен")
)

// DocumentID — ненулевая идентичность буфера в сеансе; не путь и не native handle.
type DocumentID uint64

// RootID — ID страницы immutable root в связанном физическом поколении метаданных.
type RootID uint64

// PieceID — порядковый номер piece внутри конкретного root, начиная с 1.
// Число не является устойчивым ID диапазона между разными root.
type PieceID uint64

// HistoryID — идентичность общей истории буфера независимо от Full/Windowed проекции.
type HistoryID uint64

// Revision — монотонная версия логического документа, включая Undo/Redo.
type Revision uint64

// Add64 складывает a и b как беззнаковые координаты. Возвращает сумму
// либо ноль и ErrOverflow, если результат не помещается в uint64.
func Add64(a, b uint64) (uint64, error) {
	if b > math.MaxUint64-a {
		return 0, ErrOverflow
	}
	return a + b, nil
}

// Next возвращает revision+1 либо ErrOverflow при исчерпании uint64.
// Метод не публикует новую версию документа.
func (revision Revision) Next() (Revision, error) {
	value, err := Add64(uint64(revision), 1)
	return Revision(value), err
}

// Count отличает неизвестный агрегат от доказанного нулевого значения.
type Count struct {
	Known bool
	Value uint64
}

// Validate проверяет count: при Known=false Value обязан быть нулём.
// Возвращает ErrInvalid для противоречивого агрегата, иначе nil.
func (count Count) Validate() error {
	if !count.Known && count.Value != 0 {
		return ErrInvalid
	}
	return nil
}

// Add складывает count с other. Возвращает неизвестный Count, если хотя бы
// один корректный операнд неизвестен; иначе точную сумму. Ошибки — ErrInvalid
// для неверного операнда и ErrOverflow для переполнения известной суммы.
func (count Count) Add(other Count) (Count, error) {
	if err := count.Validate(); err != nil {
		return Count{}, err
	}
	if err := other.Validate(); err != nil {
		return Count{}, err
	}
	if !count.Known || !other.Known {
		return Count{}, nil
	}
	value, err := Add64(count.Value, other.Value)
	if err != nil {
		return Count{}, err
	}
	return Count{Known: true, Value: value}, nil
}

// DocPosition адресует исходный диапазон piece конкретного immutable root.
// Offset не считается глобальной native UTF-8 координатой.
type DocPosition struct {
	RootID  RootID
	PieceID PieceID
	Offset  uint64
}

// Validate проверяет ненулевые RootID/PieceID position; возвращает ErrInvalid
// либо nil. Существование piece и допустимость raw Offset проверяет root.
func (position DocPosition) Validate() error {
	if position.RootID == 0 || position.PieceID == 0 {
		return ErrInvalid
	}
	return nil
}

// DocRange — полуоткрытый диапазон Start..End одного root; обе позиции
// адресуют raw bytes pieces. Пустой диапазон имеет одинаковые концы.
type DocRange struct {
	Start DocPosition
	End   DocPosition
}

// Validate проверяет позиции span, одинаковый root и порядок смещений
// в одном piece. Возвращает ErrInvalid либо nil; порядок разных pieces
// и границы символов дополнительно проверяет владелец root.
func (span DocRange) Validate() error {
	if span.Start.Validate() != nil || span.End.Validate() != nil || span.Start.RootID != span.End.RootID {
		return ErrInvalid
	}
	if span.Start.PieceID == span.End.PieceID && span.Start.Offset > span.End.Offset {
		return ErrInvalid
	}
	// Порядок разных pieces проверяет дерево root, а не числовой порядок их ID.
	return nil
}

// ToNativeOffset переводит беззнаковый offset в signed 64-bit координату native.
// Возвращает ErrOverflow вместо сужения значения выше MaxInt64.
func ToNativeOffset(offset uint64) (int64, error) {
	if offset > math.MaxInt64 {
		return 0, ErrOverflow
	}
	return int64(offset), nil
}

// WindowSegment связывает локальные UTF-8 байты [LocalStart, LocalEnd)
// с raw Range root. Synthetic обозначает служебный текст, не доступный правке.
type WindowSegment struct {
	LocalStart uint64
	LocalEnd   uint64
	Range      DocRange
	Synthetic  bool
}

// WindowMap описывает одну проекцию: RootID/Revision/Generation защищают
// от устаревшего ввода, Length — длина UTF-8 окна в байтах, Segments —
// непрерывное покрытие окна, EmptyAnchor — позиция пустой проекции.
type WindowMap struct {
	RootID      RootID
	Revision    Revision
	Generation  uint64
	Length      uint64
	EmptyAnchor DocPosition
	Segments    []WindowSegment
}

// Validate проверяет версии window, signed-native длину и непрерывное
// покрытие Segments; для пустого окна требует корректный EmptyAnchor.
// Возвращает ErrInvalid/ErrOverflow либо nil, без чтения текста с диска.
func (window WindowMap) Validate() error {
	if window.RootID == 0 || window.Revision == 0 || window.Generation == 0 {
		return ErrInvalid
	}
	if _, err := ToNativeOffset(window.Length); err != nil {
		return err
	}
	if window.Length == 0 {
		if len(window.Segments) != 0 || window.EmptyAnchor.Validate() != nil || window.EmptyAnchor.RootID != window.RootID {
			return ErrInvalid
		}
		return nil
	}
	end := uint64(0)
	for _, segment := range window.Segments {
		if segment.LocalStart != end || segment.LocalEnd <= segment.LocalStart || segment.LocalEnd > window.Length {
			return ErrInvalid
		}
		if !segment.Synthetic && (segment.Range.Validate() != nil || segment.Range.Start.RootID != window.RootID) {
			return ErrInvalid
		}
		end = segment.LocalEnd
	}
	if end != window.Length {
		return ErrInvalid
	}
	return nil
}

// Segment возвращает диапазон для последующего перевода через codec/provenance.
// Разница raw/UTF-8 длин запрещает просто прибавлять native offset к DocPosition.
func (window WindowMap) Segment(offset uint64, revision Revision, generation uint64) (WindowSegment, error) {
	if revision != window.Revision || generation != window.Generation {
		return WindowSegment{}, ErrStale
	}
	if err := window.Validate(); err != nil {
		return WindowSegment{}, err
	}
	if offset > window.Length {
		return WindowSegment{}, ErrInvalid
	}
	if window.Length == 0 {
		return WindowSegment{Range: DocRange{Start: window.EmptyAnchor, End: window.EmptyAnchor}}, nil
	}
	for index, segment := range window.Segments {
		if offset < segment.LocalEnd || (offset == segment.LocalEnd && index == len(window.Segments)-1) {
			if segment.Synthetic {
				return WindowSegment{}, ErrSynthetic
			}
			return segment, nil
		}
	}
	return WindowSegment{}, ErrInvalid
}
