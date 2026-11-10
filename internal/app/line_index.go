package app

import (
	"context"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/command"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// lineCoordinate хранит только запрошенную исходную запись, не весь line index.
type lineCoordinate struct {
	startRaw, endRaw, nextRaw uint64
	utf8Start, utf8End        uint64
	encodedStart, encodedEnd  uint64
	ending                    document.EOL
}

// lineCoordinates — sparse endpoints всех marks/операций одного immutable root.
type lineCoordinates struct {
	rows                                 map[uint64]lineCoordinate
	lines                                uint64
	endingBytes                          uint64
	encoding                             document.Encoding
	cursorRaw, cursorEncoded, cursorLine uint64
}

// lineEndingText возвращает только три подтверждённых исходных окончания.
func lineEndingText(ending document.EOL) string {
	switch ending {
	case document.LF:
		return "\n"
	case document.CR:
		return "\r"
	case document.CRLF:
		return "\r\n"
	}
	return ""
}

// lineEndingBytes оценивает encoded длину ASCII окончания в выбранном формате.
func lineEndingBytes(ending document.EOL, encoding document.Encoding) uint64 {
	count := uint64(len(lineEndingText(ending)))
	if encoding == document.UTF16LE || encoding == document.UTF16BE {
		count *= 2
	}
	return count
}

// collectLineCoordinates читает root один раз и сохраняет O(marks) endpoints.
// Буквальные большие строки не копируются; CR переносится через pieces/порции.
func (e *Editor) collectLineCoordinates(ctx context.Context, marks []command.LineMark, mutates bool) (*lineCoordinates, error) {
	wanted := map[uint64]bool{1: true}
	add := func(line uint64) {
		if line == 0 {
			return
		}
		wanted[line] = true
		if line > 1 {
			wanted[line-1] = true
		}
		if line < math.MaxUint64 {
			wanted[line+1] = true
		}
	}
	for _, mark := range marks {
		if mark.Line == 0 {
			return nil, command.ErrLinePlan
		}
		kind, count, err := command.ParseLineMark(ctx, mark.Text)
		if err != nil {
			return nil, err
		}
		add(mark.Line)
		if kind == "D" {
			if count-1 > math.MaxUint64-mark.Line {
				return nil, command.ErrLinePlan
			}
			add(mark.Line + (count - 1))
		}
	}
	result := &lineCoordinates{rows: make(map[uint64]lineCoordinate, len(wanted)), endingBytes: lineEndingBytes(e.Root.Format().InsertionEOL, e.Root.Format().Encoding), encoding: e.Root.Format().Encoding}
	cursorRaw, err := e.Root.StoredOffsetOf(ctx, e.View.Snapshot().Cursor)
	if err != nil {
		return nil, err
	}
	result.cursorRaw = cursorRaw
	whole, err := e.WholeRange(ctx)
	if err != nil {
		return nil, err
	}
	provenance, err := document.NewProvenance(e.Root)
	if err != nil {
		return nil, err
	}
	counter := source.NewLineCounter(1, 0)
	var raw, utf8Offset, encoded, firstRaw, firstUTF8, firstEncoded uint64
	complete := func(ending source.LineEnding, nextUTF8, nextEncoded uint64) error {
		endingUTF8 := uint64(len(lineEndingText(ending.Kind)))
		endingEncoded := lineEndingBytes(ending.Kind, e.Root.Format().Encoding)
		if nextUTF8 < endingUTF8 || mutates && nextEncoded < endingEncoded {
			return document.ErrInvalid
		}
		endEncoded := uint64(0)
		if mutates {
			endEncoded = nextEncoded - endingEncoded
		}
		if wanted[ending.Line] {
			result.rows[ending.Line] = lineCoordinate{startRaw: firstRaw, endRaw: ending.TerminatorStart, nextRaw: ending.NextLineStart, utf8Start: firstUTF8, utf8End: nextUTF8 - endingUTF8, encodedStart: firstEncoded, encodedEnd: endEncoded, ending: ending.Kind}
		}
		if cursorRaw >= firstRaw && cursorRaw < ending.NextLineStart {
			result.cursorLine = ending.Line
		}
		firstRaw, firstUTF8, firstEncoded = ending.NextLineStart, nextUTF8, nextEncoded
		return nil
	}
	err = source.ReadRootRunes(ctx, provenance, whole, e.Resolver(), func(value source.RootRune) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		width := value.Range.End.Offset - value.Range.Start.Offset
		nextRaw, err := document.Add64(raw, width)
		if err != nil {
			return err
		}
		// Длина проекции единицы берётся из RootRune: недопустимая единица занимает
		// 1 или 3 байта, а не длину U+FFFD.
		nextUTF8, err := document.Add64(utf8Offset, uint64(value.Len()))
		if err != nil {
			return err
		}
		nextEncoded := encoded
		if mutates {
			// Encoder восстанавливает недопустимую единицу в исходные байты, поэтому
			// её закодированная ширина равна raw-ширине.
			encodedWidth := width
			if value.Invalid == 0 {
				encodedWidth, err = source.EncodedRuneBytes(e.Root.Format().Encoding, value.Value)
				if err != nil {
					return err
				}
			}
			nextEncoded, err = document.Add64(encoded, encodedWidth)
			if err != nil {
				return err
			}
		}
		if cursorRaw == raw {
			result.cursorEncoded = encoded
		}
		if cursorRaw == nextRaw {
			result.cursorEncoded = nextEncoded
		}
		ending, done, err := counter.Feed(source.DecodedRune{Value: value.Value, RawStart: raw, RawEnd: nextRaw})
		if err != nil {
			return err
		}
		if done {
			u, c := nextUTF8, nextEncoded
			if ending.Kind == document.CR {
				u, c = utf8Offset, encoded
			}
			if err = complete(ending, u, c); err != nil {
				return err
			}
		}
		raw, utf8Offset, encoded = nextRaw, nextUTF8, nextEncoded
		return nil
	})
	if err != nil {
		return nil, err
	}
	ending, done, err := counter.Finish()
	if err != nil {
		return nil, err
	}
	if done {
		if err = complete(ending, utf8Offset, encoded); err != nil {
			return nil, err
		}
	}
	result.lines = counter.State().Line
	if cursorRaw == raw {
		result.cursorLine = result.lines
		result.cursorEncoded = encoded
	}
	result.rows[result.lines] = lineCoordinate{startRaw: firstRaw, endRaw: raw, nextRaw: raw, utf8Start: firstUTF8, utf8End: utf8Offset, encodedStart: firstEncoded, encodedEnd: encoded}
	return result, nil
}

// span возвращает исходный диапазон без последнего EOL, с отдельным separator.
func (i *lineCoordinates) span(ctx context.Context, e *Editor, first, last uint64) (document.DocRange, document.EOL, error) {
	a, ok := i.rows[first]
	if !ok {
		return document.DocRange{}, "", document.ErrInvalid
	}
	b, ok := i.rows[last]
	if !ok || first > last {
		return document.DocRange{}, "", document.ErrInvalid
	}
	start, err := e.Root.PositionAtStoredOffset(ctx, a.startRaw)
	if err != nil {
		return document.DocRange{}, "", err
	}
	end, err := e.Root.PositionAtStoredOffset(ctx, b.endRaw)
	return document.DocRange{Start: start, End: end}, b.ending, err
}

// measure возвращает encoded lengths sparse диапазона для дискового preflight.
func (i *lineCoordinates) measure(first, last uint64) (command.LineMeasure, error) {
	a, ok := i.rows[first]
	if !ok {
		return command.LineMeasure{}, document.ErrInvalid
	}
	b, ok := i.rows[last]
	if !ok || a.encodedStart > b.encodedEnd {
		return command.LineMeasure{}, document.ErrInvalid
	}
	width := lineEndingBytes(b.ending, i.encoding)
	return command.LineMeasure{BodyBytes: b.encodedEnd - a.encodedStart, EndingBytes: width}, nil
}

// plannedCursor сохраняет исходную identity, при удалении выбирает ближайшую
// следующую/предыдущую сохранённую запись. Offsets уже encoded для нового add store.
func (i *lineCoordinates) plannedCursor(plan *command.LinePlan) (uint64, uint64, error) {
	if !plan.Mutates {
		return i.cursorRaw, max(uint64(1), i.cursorLine), nil
	}
	var prefix, records, target, targetLine, chosenSource uint64
	priority := 3
	for index, segment := range plan.Segments {
		body, ending, count := uint64(0), i.endingBytes, uint64(1)
		if !segment.Blank {
			a, ok := i.rows[segment.First]
			if !ok {
				return 0, 0, ErrInvalid
			}
			b, ok := i.rows[segment.Last]
			if !ok || a.encodedStart > b.encodedEnd {
				return 0, 0, ErrInvalid
			}
			body = b.encodedEnd - a.encodedStart
			if b.ending != "" {
				ending = lineEndingBytes(b.ending, i.encoding)
			}
			count = segment.Last - segment.First + 1
			if segment.Original {
				candidatePriority := 3
				candidateSource := segment.First
				offset := uint64(0)
				lineOffset := uint64(0)
				if i.cursorLine >= segment.First && i.cursorLine <= segment.Last {
					candidatePriority = 0
					candidateSource = i.cursorLine
					lineOffset = i.cursorLine - segment.First
					if i.cursorEncoded < a.encodedStart {
						return 0, 0, ErrInvalid
					}
					offset = min(body, i.cursorEncoded-a.encodedStart)
				} else if segment.First > i.cursorLine {
					candidatePriority = 1
				} else {
					candidatePriority = 2
					candidateSource = segment.Last
					offset = body
					lineOffset = count - 1
				}
				if candidatePriority < priority || candidatePriority == 1 && priority == 1 && candidateSource < chosenSource || candidatePriority == 2 && priority == 2 && candidateSource > chosenSource {
					if offset > math.MaxUint64-prefix || lineOffset > math.MaxUint64-records-1 {
						return 0, 0, document.ErrOverflow
					}
					priority, chosenSource = candidatePriority, candidateSource
					target, targetLine = prefix+offset, records+lineOffset+1
				}
			}
		}
		if segment.Repeat == 0 || body > math.MaxUint64/segment.Repeat || count > math.MaxUint64/segment.Repeat {
			return 0, 0, document.ErrOverflow
		}
		body *= segment.Repeat
		count *= segment.Repeat
		separators := segment.Repeat
		if index == len(plan.Segments)-1 {
			separators--
		}
		if ending == 0 || separators > math.MaxUint64/ending || separators*ending > math.MaxUint64-body {
			return 0, 0, document.ErrOverflow
		}
		size := body + separators*ending
		if size > math.MaxUint64-prefix || count > math.MaxUint64-records {
			return 0, 0, document.ErrOverflow
		}
		prefix += size
		records += count
	}
	if priority == 3 {
		return 0, 1, nil
	}
	return target, targetLine, nil
}
