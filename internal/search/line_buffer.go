package search

import (
	"context"
	"errors"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// lineBufferBytes ограничивает текущий декодированный буфер, не длину строки.
const lineBufferBytes = 64 << 10

// LineScratch — принадлежащий worker временный файл. ReadAt/WriteAt получают ctx,
// заимствованный data и неотрицательный offset; возвращают число bytes/ошибку.
// Владелец отвечает за I/O deadlines, квоту, закрытие и удаление файла.
type LineScratch interface {
	ReadAt(context.Context, []byte, int64) (int, error)
	WriteAt(context.Context, []byte, int64) (int, error)
}

// PreparedLine заимствована только до возврата обработчика ScanLines. Короткая
// строка остаётся в bounded RAM, длинная — в scratch; обе читаются одинаково.
type PreparedLine struct {
	// Number — исходный номер с 1; UTF8Start — начало текста без BOM с 0.
	Number, UTF8Start uint64
	// RawStart/RawEnd — исходные byte offsets без EOL; NextRaw включает EOL.
	RawStart, RawEnd, NextRaw uint64
	// Bytes — полный размер UTF-8 текста, не экранного фрагмента.
	Bytes uint64
	// EOL пуст для последней строки без окончания, иначе LF/CR/CRLF.
	EOL document.EOL
	// short заимствует текущий буфер, scratch содержит подготовленный длинный текст.
	short   []byte
	scratch LineScratch
}

// ResidentBytes возвращает заимствованный read-only UTF-8 span короткой строки
// и ok=true, пока действует callback ScanLines. Для дисковой строки ok=false:
// caller использует Stream, полная materialization не выполняется. Массив нельзя
// менять или сохранять после callback; метод не делает I/O и не создаёт копию.
func (line PreparedLine) ResidentBytes() (data []byte, ok bool) {
	if line.scratch != nil || uint64(len(line.short)) != line.Bytes {
		return nil, false
	}
	return line.short, true
}

// ReadAt копирует UTF-8 bytes строки в caller-owned data с нулевого offset,
// не включая хвост scratch от предыдущей строки. ctx задаёт отмену/I/O deadline;
// порция ≤256 КиБ. Возвращает число bytes и EOF при выходе за логический конец,
// ошибку контекста/чтения/границ; заимствованный data не сохраняется.
func (line PreparedLine) ReadAt(ctx context.Context, data []byte, offset uint64) (int, error) {
	if ctx == nil || len(data) > 256<<10 || offset > line.Bytes || offset > math.MaxInt64 || line.scratch == nil && uint64(len(line.short)) != line.Bytes {
		return 0, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	count := min(uint64(len(data)), line.Bytes-offset)
	n := 0
	if line.scratch == nil {
		n = copy(data, line.short[offset:offset+count])
	} else if count > 0 {
		var err error
		n, err = line.scratch.ReadAt(ctx, data[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return n, err
		}
		if n != int(count) {
			return n, io.ErrUnexpectedEOF
		}
	}
	if n < len(data) {
		return n, io.EOF
	}
	return n, nil
}

// Stream читает весь UTF-8 текст строки порциями ≤64 КиБ. ctx задаёт отмену,
// emit заимствует bytes только до возврата; возвращает ошибку чтения/emit/контекста.
// Дисковый хвост от прошлой более длинной строки никогда не включается в выдачу.
func (line PreparedLine) Stream(ctx context.Context, emit func([]byte) error) error {
	if ctx == nil || emit == nil || line.scratch == nil && uint64(len(line.short)) != line.Bytes {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if line.scratch == nil {
		return emit(line.short)
	}
	buffer := make([]byte, lineBufferBytes)
	for offset := uint64(0); offset < line.Bytes; {
		if err := ctx.Err(); err != nil {
			return err
		}
		next := min(line.Bytes-offset, uint64(len(buffer)))
		n, err := line.scratch.ReadAt(ctx, buffer[:next], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n != int(next) {
			return io.ErrUnexpectedEOF
		}
		if err = emit(buffer[:n]); err != nil {
			return err
		}
		offset += uint64(n)
	}
	return ctx.Err()
}

// Materialize допускает ровно одну UTF-8 копию строки через admit перед make.
// ctx задаёт отмену, use заимствует bytes до возврата; кредит снимается после use.
// Возвращает ошибку ресурса/чтения/use. Для regexp массивы captures допускаются
// дополнительно Matcher; полная raw копия или []rune не создаются.
func (line PreparedLine) Materialize(ctx context.Context, admit Admission, use func([]byte) error) error {
	if ctx == nil || admit == nil || use == nil || line.Bytes > math.MaxInt || line.scratch == nil && uint64(len(line.short)) != line.Bytes {
		return ErrInvalid
	}
	if line.scratch == nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return use(line.short)
	}
	if line.Bytes > math.MaxUint64-lineBufferBytes {
		return ErrResource
	}
	release, err := admit(ctx, line.Bytes+lineBufferBytes)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrInvalid
	}
	defer release()
	text := make([]byte, int(line.Bytes))
	offset := 0
	if err = line.Stream(ctx, func(part []byte) error { offset += copy(text[offset:], part); return nil }); err != nil {
		return err
	}
	return use(text)
}

// lineDraft переиспользует единственный UTF-8 буфер и scratch для текущей строки.
type lineDraft struct {
	// line хранит координаты текущей строки, buffer ещё не сброшенные UTF-8 bytes.
	line   PreparedLine
	buffer []byte
	// scratch — доступная файловая capability; written — подтверждённые bytes строки.
	scratch LineScratch
	written uint64
	// spilled отличает длинную строку от короткого буфера при written == 0.
	spilled bool
}

// flush записывает ограниченную порцию; short write не считается подготовкой строки.
func (d *lineDraft) flush(ctx context.Context) error {
	if len(d.buffer) == 0 {
		return nil
	}
	if d.scratch == nil {
		return ErrResource
	}
	if d.written > math.MaxInt64-uint64(len(d.buffer)) {
		return source.ErrNaturalLimit
	}
	n, err := d.scratch.WriteAt(ctx, d.buffer, int64(d.written))
	if err != nil {
		return err
	}
	if n != len(d.buffer) {
		return io.ErrShortWrite
	}
	d.written += uint64(n)
	d.buffer = d.buffer[:0]
	d.spilled = true
	return nil
}

// append добавляет одну полную единицу проекции, не разрезая её при сбросе.
// Недопустимая единица добавляется своими байтами проекции, а не U+FFFD.
func (d *lineDraft) append(ctx context.Context, value source.DecodedRune) error {
	n := value.Len()
	if len(d.buffer)+n > cap(d.buffer) {
		if err := d.flush(ctx); err != nil {
			return err
		}
	}
	if d.line.Bytes > math.MaxUint64-uint64(n) {
		return source.ErrNaturalLimit
	}
	d.buffer = value.AppendUTF8(d.buffer)
	d.line.Bytes += uint64(n)
	d.line.RawEnd = value.RawEnd
	return nil
}

// finish вызывает emit только после полной подготовки строки. Пустой хвост после
// завершающего EOL не создаёт искусственный результат; EOF обрабатывается вызывающим.
func (d *lineDraft) finish(ctx context.Context, rawEnd, nextRaw uint64, eol document.EOL, emit func(PreparedLine) error) error {
	if d.spilled {
		if err := d.flush(ctx); err != nil {
			return err
		}
		d.line.scratch = d.scratch
	} else {
		d.line.short = d.buffer
	}
	d.line.RawEnd, d.line.NextRaw, d.line.EOL = rawEnd, nextRaw, eol
	if err := emit(d.line); err != nil {
		return err
	}
	// Имена EOL — "CRLF"/"LF"/"CR", их длина не равна числу UTF-8 bytes.
	eolBytes := uint64(0)
	if eol == document.CRLF {
		eolBytes = 2
	} else if eol == document.CR || eol == document.LF {
		eolBytes = 1
	}
	if d.line.Number == math.MaxUint64 || d.line.Bytes > math.MaxUint64-d.line.UTF8Start || eolBytes > math.MaxUint64-d.line.UTF8Start-d.line.Bytes {
		return source.ErrNaturalLimit
	}
	nextUTF8 := d.line.UTF8Start + d.line.Bytes + eolBytes
	d.line = PreparedLine{Number: d.line.Number + 1, UTF8Start: nextUTF8, RawStart: nextRaw, RawEnd: nextRaw, NextRaw: nextRaw}
	d.buffer = d.buffer[:0]
	d.written, d.spilled = 0, false
	return nil
}

// lineParser общий для raw файла и rune потока immutable root: исходные offsets
// уже предоставлены strict decoder, поэтому смена piece encoding не теряет карту.
type lineParser struct {
	// ctx/emit принадлежат одному синхронному обходу, draft — одной текущей строке.
	ctx   context.Context
	emit  func(PreparedLine) error
	draft lineDraft
	// pendingCR переносит неопределённый CR через chunk/piece границу.
	pendingCR *source.DecodedRune
}

// newLineParser подготавливает bounded буфер с координатой следующей полной строки.
func newLineParser(ctx context.Context, raw, utf8Offset, line uint64, scratch LineScratch, emit func(PreparedLine) error) *lineParser {
	return &lineParser{ctx: ctx, emit: emit, draft: lineDraft{line: PreparedLine{Number: line, UTF8Start: utf8Offset, RawStart: raw, RawEnd: raw, NextRaw: raw}, buffer: make([]byte, 0, lineBufferBytes), scratch: scratch}}
}

// consume трактует CRLF одинаково в исходном файле и через границы root pieces.
func (p *lineParser) consume(value source.DecodedRune) error {
	if p.pendingCR != nil {
		cr := *p.pendingCR
		p.pendingCR = nil
		if value.Value == '\n' {
			return p.draft.finish(p.ctx, cr.RawStart, value.RawEnd, document.CRLF, p.emit)
		}
		if err := p.draft.finish(p.ctx, cr.RawStart, cr.RawEnd, document.CR, p.emit); err != nil {
			return err
		}
	}
	switch value.Value {
	case '\r':
		copyCR := value
		p.pendingCR = &copyCR
		return nil
	case '\n':
		return p.draft.finish(p.ctx, value.RawStart, value.RawEnd, document.LF, p.emit)
	default:
		return p.draft.append(p.ctx, value)
	}
}

// finish выпускает последнюю полную строку; пустой документ имеет исходную строку 1,
// но завершающий EOL не добавляет искусственную строку результата.
func (p *lineParser) finish() error {
	if p.pendingCR != nil {
		return p.draft.finish(p.ctx, p.pendingCR.RawStart, p.pendingCR.RawEnd, document.CR, p.emit)
	}
	if p.draft.line.Bytes != 0 || p.draft.line.Number == 1 {
		return p.draft.finish(p.ctx, p.draft.line.RawEnd, p.draft.line.RawEnd, "", p.emit)
	}
	return p.ctx.Err()
}

// ScanLines декодирует полный stream строго по format без полного raw/UTF-8/[]rune
// массива. ctx задаёт отмену; stream синхронно передаёт исходные bytes и уважает
// ошибку callback. scratch переиспользуется после emit, который обязан синхронно
// потребить PreparedLine. Возвращает ошибку кодировки/I/O/emit/контекста; ранее
// подтверждённые строки сохраняются, текущая неполная строка не публикуется.
func ScanLines(ctx context.Context, stream func(func([]byte) error) error, format document.Format, scratch LineScratch, emit func(PreparedLine) error) error {
	if ctx == nil || stream == nil || emit == nil || format.Validate() != nil {
		return ErrInvalid
	}
	decoder, err := source.NewDecoder(format.Encoding, format.BOM)
	if err != nil {
		return err
	}
	preamble, err := source.Preamble(format)
	if err != nil {
		return err
	}
	start := uint64(len(preamble))
	parser := newLineParser(ctx, start, 0, 1, scratch, emit)
	var inputError error
	err = stream(func(data []byte) error {
		if inputError != nil {
			return inputError
		}
		for len(data) > 0 {
			n := min(len(data), lineBufferBytes)
			if inputError = decoder.Feed(ctx, data[:n], false, parser.consume); inputError != nil {
				return inputError
			}
			data = data[n:]
		}
		return ctx.Err()
	})
	if err != nil {
		return err
	}
	if inputError != nil {
		return inputError
	}
	if err = decoder.Feed(ctx, nil, true, parser.consume); err != nil {
		return err
	}
	return parser.finish()
}

// ScanRootLines читает root/resolver одним проходом по original pieces, включая
// смешанные кодировки разных pieces. ctx задаёт отмену; scratch и emit имеют тот же
// lifetime, что у ScanLines. observer (если задан) получает реальные raw bytes и
// логические stored offsets для живого prefix hash без второго прохода.
// Возвращает ошибки версий/кодировок/I/O/callback; RawStart/End здесь относятся к
// логическому stored пространству root без BOM, UTF8Start — к декодированному тексту.
func ScanRootLines(ctx context.Context, root *document.Root, resolver source.PieceResolver, scratch LineScratch, observer func(offset uint64, data []byte) error, emit func(PreparedLine) error) error {
	return scanRootLines(ctx, root, resolver, scratch, nil, observer, emit)
}

// ScanRootLinesFrom возобновляет тот же pinned root с подтверждённой checkpoint.
// ctx управляет I/O; root/resolver/scratch/observer/emit имеют контракт ScanRootLines.
// Prefix SHA и source version проверяются вызывающим через VerifyResume до вызова.
// Возвращает ошибку версии/адреса/кодировки/I/O/callback без повторения старых строк.
func ScanRootLinesFrom(ctx context.Context, root *document.Root, resolver source.PieceResolver, scratch LineScratch, checkpoint Checkpoint, observer func(offset uint64, data []byte) error, emit func(PreparedLine) error) error {
	if checkpoint.valid() != nil || checkpoint.RootPosition == (document.DocPosition{}) || !checkpoint.Decoder.UTF8Offset.Known {
		return ErrCheckpointCorrupt
	}
	return scanRootLines(ctx, root, resolver, scratch, &checkpoint, observer, emit)
}

// scanRootLines разделяет обычное чтение и restart без второго текстового decoder.
func scanRootLines(ctx context.Context, root *document.Root, resolver source.PieceResolver, scratch LineScratch, checkpoint *Checkpoint, observer func(offset uint64, data []byte) error, emit func(PreparedLine) error) error {
	if ctx == nil || root == nil || resolver == nil || emit == nil {
		return ErrInvalid
	}
	provenance, err := document.NewProvenance(root)
	if err != nil {
		return err
	}
	span, err := provenance.WholeRange(ctx)
	if err != nil {
		return err
	}
	rawStart, utf8Start, lineNumber := uint64(0), uint64(0), uint64(1)
	if checkpoint != nil {
		if checkpoint.Version.RootID != root.ID() || checkpoint.Format != root.Format() {
			return document.ErrStale
		}
		stored, err := root.StoredOffsetOf(ctx, checkpoint.RootPosition)
		if err != nil || stored != checkpoint.ConfirmedRaw {
			return ErrCheckpointCorrupt
		}
		span.Start = checkpoint.RootPosition
		rawStart, utf8Start, lineNumber = stored, checkpoint.Decoder.UTF8Offset.Value, checkpoint.Lines.Line
	}
	parser := newLineParser(ctx, rawStart, utf8Start, lineNumber, scratch, emit)
	raw := rawStart
	var observed func(uint64, []byte) error
	if observer != nil {
		observed = func(offset uint64, data []byte) error {
			start, err := document.Add64(rawStart, offset)
			if err != nil {
				return err
			}
			return observer(start, data)
		}
	}
	err = source.ReadRootRunesObserved(ctx, provenance, span, resolver, observed, func(value source.RootRune) error {
		if value.Range.Start.PieceID != value.Range.End.PieceID || value.Range.End.Offset <= value.Range.Start.Offset {
			return ErrInvalid
		}
		next, err := document.Add64(raw, value.Range.End.Offset-value.Range.Start.Offset)
		if err != nil {
			return err
		}
		utf8Offset, err := document.Add64(utf8Start, value.RangeUTF8Offset)
		if err != nil {
			return err
		}
		// Invalid/Unit переносятся, чтобы строка получила байты проекции
		// недопустимой единицы, а не U+FFFD.
		decoded := source.DecodedRune{Value: value.Value, Invalid: value.Invalid, Unit: value.Unit, RawStart: raw, RawEnd: next, UTF8Offset: document.Count{Known: true, Value: utf8Offset}}
		raw = next
		return parser.consume(decoded)
	})
	if err != nil {
		return err
	}
	return parser.finish()
}
