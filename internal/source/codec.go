package source

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf16"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"golang.org/x/text/encoding/charmap"
)

var (
	// ErrInvalidEncoding — недопустимые байты или параметры кодировки.
	ErrInvalidEncoding = errors.New("недопустимые байты или параметры кодировки")
	// ErrBOM — ожидаемый BOM отсутствует или повреждён.
	ErrBOM = errors.New("ожидаемый BOM отсутствует или повреждён")
	// ErrUnrepresentable — символ не представим в выбранной кодировке.
	ErrUnrepresentable = errors.New("символ не представим в выбранной кодировке")
	// ErrCodecClosed — кодировщик завершён или требует перезапуска.
	ErrCodecClosed = errors.New("кодировщик завершён или требует перезапуска")
)

// CodecError связывает raw byte Offset неверного ввода со скрытой cause.
// Error показывает только offset, Unwrap сохраняет errors.Is без вывода bytes.
type CodecError struct {
	Offset uint64
	cause  error
}

// Error возвращает только числовой raw Offset ошибки, без исходных байтов
// или текста cause. Параметров нет; исходная причина доступна через Unwrap.
func (e *CodecError) Error() string {
	return fmt.Sprintf("ошибка кодировки на байте %d", e.Offset)
}

// Unwrap возвращает сохранённую исходную причину для errors.Is/As.
// Полученную ошибку нельзя сериализовать в журнал без фильтрации чувствительных данных.
func (e *CodecError) Unwrap() error { return e.cause }

// DecodedRune — Unicode scalar Value с исходным полуинтервалом RawStart/
// RawEnd в байтах и UTF8Offset перед этим scalar (Count с явной известностью).
// BOM не является текстовым scalar, raw координаты относятся к store/источнику.
type DecodedRune struct {
	Value            rune
	RawStart, RawEnd uint64
	UTF8Offset       document.Count
}

// DecoderState — checkpoint одной Encoding: BOM/BOMDone отражают header,
// Finished/Failed запрещают продолжение, Piece отделяет raw диапазон без BOM.
// InputOffset — принятые raw bytes, UTF8Offset — декодированные UTF-8 bytes;
// Carry/CarryBytes держат до трёх незавершённых bytes, остальные нулевые.
// RestoreDecoder проверяет их совместные invariants, не source-version.
type DecoderState struct {
	Encoding                       document.Encoding
	BOM, BOMDone, Finished, Failed bool
	Piece                          bool
	InputOffset                    uint64
	UTF8Offset                     document.Count
	Carry                          [4]byte
	CarryBytes                     uint8
}

// Decoder последовательно обновляет state без полной строки/массива scalars.
// Не разделяется между операциями; immutable checkpoint возвращается копией.
type Decoder struct{ state DecoderState }

// codecFormat проверяет сочетание encoding/BOM через единые правила document.Format.
func codecFormat(encoding document.Encoding, bom bool) error {
	if (document.Format{Encoding: encoding, BOM: bom, InsertionEOL: document.LF}).Validate() != nil {
		return ErrInvalidEncoding
	}
	return nil
}

// NewDecoder принимает поддержанную encoding и требование bom в начале потока.
// Возвращает новый Decoder либо ErrInvalidEncoding для неверного сочетания;
// UTF-16 требует BOM, legacy запрещает его. Caller последовательно подаёт
// порции Feed; декодер не открывает файлы и не заменяет неверные байты.
func NewDecoder(encoding document.Encoding, bom bool) (*Decoder, error) {
	if err := codecFormat(encoding, bom); err != nil {
		return nil, err
	}
	return &Decoder{state: DecoderState{Encoding: encoding, BOM: bom, BOMDone: !bom, UTF8Offset: document.Count{Known: true}}}, nil
}

// NewPieceDecoder читает уже выделенный raw диапазон base/add. BOM относится
// к документу, а не к отдельным pieces; offset остаётся координатой store.
func NewPieceDecoder(encoding document.Encoding, offset uint64) (*Decoder, error) {
	if (encoding == document.UTF16LE || encoding == document.UTF16BE) && offset%2 != 0 {
		return nil, ErrInvalidEncoding
	}
	return RestoreDecoder(DecoderState{Encoding: encoding, Piece: true, BOMDone: true,
		InputOffset: offset, UTF8Offset: document.Count{Known: true}})
}

// Checkpoint возвращает копию полного DecoderState, включая незавершённый
// символ/BOM. Состояние принадлежит caller; продолжать его можно только с
// теми же bytes/source-version, которую отдельно фиксирует SparseAnchor.
func (d *Decoder) Checkpoint() DecoderState { return d.state }

// RestoreDecoder принимает state с согласованными encoding/BOM/piece,
// input/carry/UTF8 offsets и флагами. Возвращает новый Decoder либо
// ErrInvalidEncoding при failed/противоречивом/невалидном состоянии.
// Файл не читает и правильность source-version/байтов caller проверяет отдельно.
func RestoreDecoder(state DecoderState) (*Decoder, error) {
	if state.BOM && state.BOMDone && (uint64(state.CarryBytes) > state.InputOffset || state.InputOffset-uint64(state.CarryBytes) < uint64(len(bomBytes(state.Encoding)))) {
		return nil, ErrInvalidEncoding
	}
	bomFormat := state.BOM
	if state.Piece {
		if state.BOM || !state.BOMDone {
			return nil, ErrInvalidEncoding
		}
		bomFormat = state.Encoding == document.UTF16LE || state.Encoding == document.UTF16BE
		if bomFormat && (uint64(state.CarryBytes) > state.InputOffset || (state.InputOffset-uint64(state.CarryBytes))%2 != 0) {
			return nil, ErrInvalidEncoding
		}
	}
	if codecFormat(state.Encoding, bomFormat) != nil || state.Failed || state.CarryBytes > 3 || uint64(state.CarryBytes) > state.InputOffset || state.UTF8Offset.Validate() != nil || state.Finished && state.CarryBytes != 0 || !state.BOM && !state.BOMDone || !state.BOMDone && state.InputOffset != uint64(state.CarryBytes) {
		return nil, ErrInvalidEncoding
	}
	for _, b := range state.Carry[state.CarryBytes:] {
		if b != 0 {
			return nil, ErrInvalidEncoding
		}
	}
	return &Decoder{state: state}, nil
}

// legacyMap выбирает точную charmap CP1251/1252/KOI8R/CP866; прочие encoding дают nil.
func legacyMap(encoding document.Encoding) *charmap.Charmap {
	switch encoding {
	case document.CP1251:
		return charmap.Windows1251
	case document.CP1252:
		return charmap.Windows1252
	case document.KOI8R:
		return charmap.KOI8R
	case document.CP866:
		return charmap.CodePage866
	}
	return nil
}

// EncodedRuneBytes даёт точную raw длину проверенного символа, без BOM.
// EncodedRuneBytes принимает поддержанную encoding и Unicode scalar value.
// Возвращает точное число raw bytes без BOM, ErrInvalidEncoding для неверных
// аргументов либо ErrUnrepresentable для отсутствующего legacy символа.
// Ничего не записывает и не подставляет символ замены.
func EncodedRuneBytes(encoding document.Encoding, value rune) (uint64, error) {
	if !utf8.ValidRune(value) {
		return 0, ErrInvalidEncoding
	}
	switch encoding {
	case document.UTF8:
		return uint64(utf8.RuneLen(value)), nil
	case document.UTF16LE, document.UTF16BE:
		if value > 0xffff {
			return 4, nil
		}
		return 2, nil
	}
	mapping := legacyMap(encoding)
	if mapping == nil {
		return 0, ErrInvalidEncoding
	}
	if _, ok := mapping.EncodeRune(value); !ok {
		return 0, ErrUnrepresentable
	}
	return 1, nil
}

// bomBytes создаёт собственные bytes BOM UTF-8/UTF-16; legacy/неизвестный тип дают nil.
func bomBytes(encoding document.Encoding) []byte {
	switch encoding {
	case document.UTF8:
		return []byte{0xef, 0xbb, 0xbf}
	case document.UTF16LE:
		return []byte{0xff, 0xfe}
	case document.UTF16BE:
		return []byte{0xfe, 0xff}
	}
	return nil
}

// Preamble возвращает собственные байты заголовка, отдельно от text pieces.
// Preamble принимает валидируемый format и возвращает owned bytes BOM либо nil
// при BOM=false. ErrInvalidEncoding означает неверное сочетание encoding/BOM/
// InsertionEOL; text pieces и исходные смешанные EOL не преобразуются.
func Preamble(format document.Format) ([]byte, error) {
	if format.Validate() != nil {
		return nil, ErrInvalidEncoding
	}
	if !format.BOM {
		return nil, nil
	}
	return bomBytes(format.Encoding), nil
}

// failure необратимо помечает Decoder Failed и связывает безопасный raw offset с cause.
func (d *Decoder) failure(offset uint64, cause error) error {
	d.state.Failed = true
	return &CodecError{Offset: offset, cause: cause}
}

// Feed не материализует строку или массив рун. emit синхронен и не должен ждать
// GUI; запись/IPC потребителя использует собственные ограниченные рабочие порции.
// Отмена проверяется не реже 256 рун (≤1024 исходных байтов UTF-8/UTF-16).
// Feed принимает обязательные ctx/emit, заимствованный input≤64 КиБ и final
// признак последней порции. Синхронно выдаёт DecodedRune по Unicode scalars,
// сохраняя carry только незавершённого символа. Возвращает ошибку параметров/
// кодировки/BOM/отмены/emit; отказ обработки блокирует продолжение, final запрещает
// неполный хвост. emit не владеет декодером и не должен ждать GUI.
func (d *Decoder) Feed(ctx context.Context, input []byte, final bool, emit func(DecodedRune) error) error {
	if ctx == nil || emit == nil || len(input) > 64<<10 {
		return ErrInvalidEncoding
	}
	if d.state.Finished || d.state.Failed {
		return ErrCodecClosed
	}
	if err := ctx.Err(); err != nil {
		return d.failure(d.state.InputOffset, err)
	}
	end, err := document.Add64(d.state.InputOffset, uint64(len(input)))
	if err != nil {
		return d.failure(d.state.InputOffset, err)
	}
	base := d.state.InputOffset - uint64(d.state.CarryBytes)
	data := input
	if d.state.CarryBytes != 0 {
		data = make([]byte, int(d.state.CarryBytes)+len(input))
		copy(data, d.state.Carry[:d.state.CarryBytes])
		copy(data[d.state.CarryBytes:], input)
	}
	d.state.Carry = [4]byte{}
	d.state.CarryBytes = 0
	offset := 0
	if !d.state.BOMDone {
		bom := bomBytes(d.state.Encoding)
		matched := min(len(data), len(bom))
		for i := 0; i < matched; i++ {
			if data[i] != bom[i] {
				return d.failure(base+uint64(i), ErrBOM)
			}
		}
		if len(data) < len(bom) {
			if final {
				return d.failure(base, ErrBOM)
			}
			copy(d.state.Carry[:], data)
			d.state.CarryBytes = uint8(len(data))
			d.state.InputOffset = end
			return nil
		}
		d.state.BOMDone = true
		offset = len(bom)
	}
	iterations := 0
	for offset < len(data) {
		if iterations%256 == 0 {
			if err := ctx.Err(); err != nil {
				return d.failure(base+uint64(offset), err)
			}
		}
		iterations++
		var value rune
		size := 0
		incomplete := false
		switch d.state.Encoding {
		case document.UTF8:
			if !utf8.FullRune(data[offset:]) {
				incomplete = true
			} else {
				value, size = utf8.DecodeRune(data[offset:])
				if value == utf8.RuneError && size == 1 {
					return d.failure(base+uint64(offset), ErrInvalidEncoding)
				}
			}
		case document.UTF16LE, document.UTF16BE:
			if len(data)-offset < 2 {
				incomplete = true
				break
			}
			var order binary.ByteOrder = binary.LittleEndian
			if d.state.Encoding == document.UTF16BE {
				order = binary.BigEndian
			}
			first := order.Uint16(data[offset:])
			size = 2
			if first >= 0xd800 && first <= 0xdbff {
				if len(data)-offset < 4 {
					incomplete = true
					break
				}
				second := order.Uint16(data[offset+2:])
				if second < 0xdc00 || second > 0xdfff {
					return d.failure(base+uint64(offset), ErrInvalidEncoding)
				}
				value = utf16.DecodeRune(rune(first), rune(second))
				size = 4
			} else if first >= 0xdc00 && first <= 0xdfff {
				return d.failure(base+uint64(offset), ErrInvalidEncoding)
			} else {
				value = rune(first)
			}
		default:
			mapping := legacyMap(d.state.Encoding)
			if mapping == nil {
				return d.failure(base+uint64(offset), ErrInvalidEncoding)
			}
			value = mapping.DecodeByte(data[offset])
			size = 1
			if value == utf8.RuneError {
				return d.failure(base+uint64(offset), ErrInvalidEncoding)
			}
		}
		if incomplete {
			if final {
				return d.failure(base+uint64(offset), ErrInvalidEncoding)
			}
			if len(data)-offset > 3 {
				return d.failure(base+uint64(offset), ErrInvalidEncoding)
			}
			copy(d.state.Carry[:], data[offset:])
			d.state.CarryBytes = uint8(len(data) - offset)
			break
		}
		next, err := d.state.UTF8Offset.Add(document.Count{Known: true, Value: uint64(utf8.RuneLen(value))})
		if err != nil {
			return d.failure(base+uint64(offset), err)
		}
		if err = emit(DecodedRune{Value: value, RawStart: base + uint64(offset), RawEnd: base + uint64(offset+size), UTF8Offset: d.state.UTF8Offset}); err != nil {
			return d.failure(base+uint64(offset), err)
		}
		d.state.UTF8Offset = next
		offset += size
	}
	d.state.InputOffset = end
	if final {
		d.state.Finished = true
	}
	return nil
}

// Encoder использует строгий UTF-8 decoder и целевую encoding; bom задаёт
// выдачу header, sentBOM однократность, failed блокирует повтор после обработки
// с ошибкой. Callback bytes заимствуются лишь на время синхронного emit.
type Encoder struct {
	decoder              *Decoder
	encoding             document.Encoding
	bom, sentBOM, failed bool
}

// NewEncoder принимает поддержанную encoding и наличие bom. Возвращает новый
// Encoder либо ErrInvalidEncoding при неверном сочетании. Feed получает
// строгий UTF-8 и выдаёт целевую кодировку; непредставимые символы не заменяются.
// BOM выдаётся один раз первым Feed, а не constructor.
func NewEncoder(encoding document.Encoding, bom bool) (*Encoder, error) {
	if err := codecFormat(encoding, bom); err != nil {
		return nil, err
	}
	decoder, _ := NewDecoder(document.UTF8, false)
	return &Encoder{decoder: decoder, encoding: encoding, bom: bom}, nil
}

// NewPieceEncoder кодирует вставку внутри документа. BOM принадлежит заголовку
// целого документа и не добавляется к каждому add piece, включая UTF-16.
// NewPieceEncoder принимает encoding raw add/base диапазона и возвращает
// Encoder без выдачи BOM либо ошибку кодировки. Даже UTF-16 piece не получает
// отдельный BOM; общий header целого документа выдаёт Preamble.
func NewPieceEncoder(encoding document.Encoding) (*Encoder, error) {
	e, err := NewEncoder(encoding, encoding == document.UTF16LE || encoding == document.UTF16BE)
	if err != nil {
		return nil, err
	}
	e.bom = false
	return e, nil
}

// emit заимствует небольшой байтовый диапазон только до возврата из callback.
// BOM/EOL сохраняются явно; замена непредставимых символов запрещена.
// Feed принимает ctx, заимствованный UTF-8 input≤64 КиБ, final последней порции
// и синхронный emit. emit заимствует bounded bytes лишь до возврата.
// Возвращает ошибку UTF-8/представимости/контекста/callback либо nil; после
// ошибки encoder не переиспользуется. Размер всей строки/документа не ограничен
// порцией, BOM и целевые EOL контролируются явным форматом.
func (e *Encoder) Feed(ctx context.Context, input []byte, final bool, emit func([]byte) error) error {
	if ctx == nil || emit == nil || len(input) > 64<<10 {
		return ErrInvalidEncoding
	}
	if e.failed {
		return ErrCodecClosed
	}
	if err := ctx.Err(); err != nil {
		e.failed = true
		return err
	}
	if !e.sentBOM {
		if e.bom {
			if err := emit(bomBytes(e.encoding)); err != nil {
				e.failed = true
				return err
			}
		}
		e.sentBOM = true
	}
	err := e.decoder.Feed(ctx, input, final, func(r DecodedRune) error {
		var buffer [4]byte
		size, err := encodeScalar(e.encoding, r.Value, &buffer)
		if err != nil {
			return err
		}
		return emit(buffer[:size])
	})
	if err != nil {
		e.failed = true
	}
	return err
}

// encodeScalar не выделяет отдельный byte buffer на символ.
func encodeScalar(encoding document.Encoding, value rune, buffer *[4]byte) (int, error) {
	if !utf8.ValidRune(value) {
		return 0, ErrInvalidEncoding
	}
	switch encoding {
	case document.UTF8:
		return utf8.EncodeRune(buffer[:], value), nil
	case document.UTF16LE, document.UTF16BE:
		var order binary.ByteOrder = binary.LittleEndian
		if encoding == document.UTF16BE {
			order = binary.BigEndian
		}
		if value < 0x10000 {
			order.PutUint16(buffer[:], uint16(value))
			return 2, nil
		}
		a, b := utf16.EncodeRune(value)
		order.PutUint16(buffer[:2], uint16(a))
		order.PutUint16(buffer[2:], uint16(b))
		return 4, nil
	default:
		mapping := legacyMap(encoding)
		if mapping == nil {
			return 0, ErrInvalidEncoding
		}
		encoded, ok := mapping.EncodeRune(value)
		if !ok {
			return 0, ErrUnrepresentable
		}
		buffer[0] = encoded
		return 1, nil
	}
}
