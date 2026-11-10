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
// Недопустимая единица исходных байтов не отвергается, а выдаётся в проекции
// байтами, недопустимыми в UTF-8: Value = utf8.RuneError, Invalid — длина её
// проекции (1 или 3), Unit — значение единицы (байт, суррогат или нечётный
// последний байт UTF-16). У корректного символа Invalid и Unit нулевые.
type DecodedRune struct {
	Value            rune
	Invalid          uint8
	Unit             uint16
	RawStart, RawEnd uint64
	UTF8Offset       document.Count
}

// Len возвращает длину проекции единицы в байтах: UTF-8 корректного символа
// либо 1 или 3 байта недопустимой единицы.
func (r DecodedRune) Len() int {
	if r.Invalid != 0 {
		return int(r.Invalid)
	}
	return utf8.RuneLen(r.Value)
}

// AppendUTF8 дописывает к dst проекцию единицы и возвращает расширенный срез.
// Недопустимая единица из одного байта выдаётся этим же байтом, единица UTF-16
// — тройкой E0|(v>>12), 80|((v>>6)&3F), 80|(v&3F), где v — значение Unit.
func (r DecodedRune) AppendUTF8(dst []byte) []byte {
	switch r.Invalid {
	case 0:
		return utf8.AppendRune(dst, r.Value)
	case 1:
		return append(dst, byte(r.Unit))
	}
	return append(dst, 0xe0|byte(r.Unit>>12), 0x80|byte(r.Unit>>6)&0x3f, 0x80|byte(r.Unit)&0x3f)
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
		// Нечётный offset без переноса — состояние после нечётного последнего байта
		// UTF-16, выданного при final; продолжение из него отвергает Feed.
		if bomFormat && (uint64(state.CarryBytes) > state.InputOffset || state.CarryBytes != 0 && (state.InputOffset-uint64(state.CarryBytes))%2 != 0) {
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
// признак последней порции. Синхронно выдаёт DecodedRune по Unicode scalars и
// недопустимым единицам проекции, сохраняя carry только корректного
// незавершённого символа. Возвращает ошибку параметров/BOM/отмены/emit; отказ
// обработки блокирует продолжение. При final неполный хвост выдаётся
// недопустимыми единицами. emit не владеет декодером и не должен ждать GUI.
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
	// Нечётный offset UTF-16 без переноса допускает RestoreDecoder только после
	// нечётного последнего байта: за ним данных быть не может.
	if (d.state.Encoding == document.UTF16LE || d.state.Encoding == document.UTF16BE) && d.state.CarryBytes == 0 && d.state.InputOffset%2 != 0 && len(input) != 0 {
		return d.failure(d.state.InputOffset, ErrInvalidEncoding)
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
		// Недопустимая единица не прерывает декодирование: value получает
		// utf8.RuneError и длину проекции в Invalid, чтобы любой файл открывался,
		// а неизменённые байты восстанавливались Encoder побайтно.
		value := DecodedRune{}
		size := 0
		incomplete := false
		switch d.state.Encoding {
		case document.UTF8:
			// При final DecodeRune возвращает (RuneError,1) и для корректного
			// незавершённого префикса, поэтому хвост выдаётся по одному байту.
			if !final && !utf8.FullRune(data[offset:]) {
				incomplete = true
			} else {
				value.Value, size = utf8.DecodeRune(data[offset:])
				if value.Value == utf8.RuneError && size == 1 {
					value.Invalid, value.Unit = 1, uint16(data[offset])
				}
			}
		case document.UTF16LE, document.UTF16BE:
			if len(data)-offset < 2 {
				// Нечётный последний байт становится единицей из одного raw-байта.
				if final {
					value = DecodedRune{Value: utf8.RuneError, Invalid: 3, Unit: uint16(data[offset])}
					size = 1
				} else {
					incomplete = true
				}
				break
			}
			var order binary.ByteOrder = binary.LittleEndian
			if d.state.Encoding == document.UTF16BE {
				order = binary.BigEndian
			}
			first := order.Uint16(data[offset:])
			size = 2
			if first >= 0xd800 && first <= 0xdbff {
				if len(data)-offset < 4 && !final {
					incomplete = true
					break
				}
				// Старший суррогат без следующего младшего — одиночная единица;
				// следующая единица декодируется отдельно.
				if len(data)-offset >= 4 {
					second := order.Uint16(data[offset+2:])
					if second >= 0xdc00 && second <= 0xdfff {
						value.Value = utf16.DecodeRune(rune(first), rune(second))
						size = 4
						break
					}
				}
				value = DecodedRune{Value: utf8.RuneError, Invalid: 3, Unit: first}
			} else if first >= 0xdc00 && first <= 0xdfff {
				value = DecodedRune{Value: utf8.RuneError, Invalid: 3, Unit: first}
			} else {
				value.Value = rune(first)
			}
		default:
			mapping := legacyMap(d.state.Encoding)
			if mapping == nil {
				return d.failure(base+uint64(offset), ErrInvalidEncoding)
			}
			value.Value = mapping.DecodeByte(data[offset])
			size = 1
			// Байт, не определённый в таблице, выдаётся в проекции им же.
			if value.Value == utf8.RuneError {
				value.Invalid, value.Unit = 1, uint16(data[offset])
			}
		}
		if incomplete {
			if len(data)-offset > 3 {
				return d.failure(base+uint64(offset), ErrInvalidEncoding)
			}
			copy(d.state.Carry[:], data[offset:])
			d.state.CarryBytes = uint8(len(data) - offset)
			break
		}
		value.RawStart, value.RawEnd, value.UTF8Offset = base+uint64(offset), base+uint64(offset+size), d.state.UTF8Offset
		// UTF8Offset считается по длине проекции: для недопустимой единицы она
		// отличается от utf8.RuneLen(RuneError).
		next, err := d.state.UTF8Offset.Add(document.Count{Known: true, Value: uint64(value.Len())})
		if err != nil {
			return d.failure(base+uint64(offset), err)
		}
		if err = emit(value); err != nil {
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

// Encoder использует UTF-8 decoder проекции и целевую encoding; bom задаёт
// выдачу header, sentBOM однократность, failed блокирует повтор после обработки
// с ошибкой. Callback bytes заимствуются лишь на время синхронного emit.
type Encoder struct {
	decoder              *Decoder
	encoding             document.Encoding
	bom, sentBOM, failed bool
	// pending/pendingLen накапливают начало тройки проекции недопустимой единицы
	// UTF-16 между байтами и порциями; tail отмечает выданный нечётный последний
	// байт UTF-16, после которого данных быть не может.
	pending    [2]byte
	pendingLen uint8
	tail       bool
}

// NewEncoder принимает поддержанную encoding и наличие bom. Возвращает новый
// Encoder либо ErrInvalidEncoding при неверном сочетании. Feed получает
// проекцию UTF-8 и выдаёт целевую кодировку, восстанавливая исходные байты
// недопустимых единиц; непредставимые символы и байты не заменяются.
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
// Feed принимает ctx, заимствованный input≤64 КиБ проекции UTF-8, final последней
// порции и синхронный emit. emit заимствует bounded bytes лишь до возврата.
// Недопустимые единицы проекции восстанавливаются в исходные байты; разорванная
// тройка UTF-16, данные после нечётного последнего байта и байт, определённый в
// legacy-таблице, дают ErrUnrepresentable. Возвращает ошибку представимости/
// контекста/callback либо nil; после ошибки encoder не переиспользуется. Размер
// всей строки/документа не ограничен порцией, BOM и целевые EOL контролируются
// явным форматом.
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
		// Вход — проекция: её недопустимые байты восстанавливаются, а корректный
		// символ после нечётного последнего байта UTF-16 или внутри тройки
		// означает, что исходных байтов у такой проекции нет.
		if e.tail || r.Invalid == 0 && e.pendingLen != 0 {
			return ErrUnrepresentable
		}
		if r.Invalid != 0 {
			return e.restore(byte(r.Unit), emit)
		}
		var buffer [4]byte
		size, err := encodeScalar(e.encoding, r.Value, &buffer)
		if err != nil {
			return err
		}
		return emit(buffer[:size])
	})
	// Незавершённая в конце проекции тройка UTF-16 не задаёт исходных байтов.
	if err == nil && final && e.pendingLen != 0 {
		err = ErrUnrepresentable
	}
	if err != nil {
		e.failed = true
	}
	return err
}

// restore выдаёт исходные байты по байту b недопустимой единицы проекции:
// UTF-8 — тот же байт; legacy — тот же байт, если он не определён в таблице;
// UTF-16 — тройку ED… как двухбайтовую единицу в порядке LE/BE, тройку
// E0 80–83 … как один нечётный последний байт. Начало тройки ждёт в pending.
func (e *Encoder) restore(b byte, emit func([]byte) error) error {
	var buffer [2]byte
	switch e.encoding {
	case document.UTF8:
		buffer[0] = b
		return emit(buffer[:1])
	case document.UTF16LE, document.UTF16BE:
		var triple [3]byte
		copy(triple[:], e.pending[:e.pendingLen])
		triple[e.pendingLen] = b
		matched, raw := utf16Triple(triple[:e.pendingLen+1])
		if matched <= int(e.pendingLen) {
			return ErrUnrepresentable
		}
		if matched < len(triple) {
			e.pending[e.pendingLen] = b
			e.pendingLen++
			return nil
		}
		e.pendingLen = 0
		value := uint16(triple[0]&0x0f)<<12 | uint16(triple[1]&0x3f)<<6 | uint16(triple[2]&0x3f)
		if raw == 1 {
			e.tail = true
			buffer[0] = byte(value)
			return emit(buffer[:1])
		}
		var order binary.ByteOrder = binary.LittleEndian
		if e.encoding == document.UTF16BE {
			order = binary.BigEndian
		}
		order.PutUint16(buffer[:], value)
		return emit(buffer[:])
	}
	if legacyMap(e.encoding).DecodeByte(b) != utf8.RuneError {
		return ErrUnrepresentable
	}
	buffer[0] = b
	return emit(buffer[:1])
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
