package source

import (
	"git.drblez.ru/drblez/uniedit/internal/document"
	"unicode/utf8"
)

// LineState — checkpoint: Line с 1, LineStart/NextRaw byte offsets;
// PendingCR и CRStart/CREnd удерживают одиночный CR до следующего scalar.
// Finished запрещает Feed; без PendingCR обе CR координаты нулевые.
type LineState struct {
	Line, LineStart, NextRaw, CRStart, CREnd uint64
	PendingCR, Finished                      bool
}

// LineEnding описывает завершённый EOL Kind: Line с 1, byte LineStart,
// TerminatorStart и NextLineStart после всего LF/CRLF/CR. Пустая строка
// сохраняет исходный номер, неполный Unicode/CRLF не считается двумя строками.
type LineEnding struct {
	Line, LineStart, TerminatorStart, NextLineStart uint64
	Kind                                            document.EOL
}

// LineCounter последовательно обновляет state по проверенным DecodedRune;
// отдельной копии строки и предположения о границе рабочей страницы нет.
type LineCounter struct{ state LineState }

// NewLineCounter принимает исходный line с 1 и byte start первой строки.
// Возвращает независимый счётчик без I/O; constructor копирует значения,
// не валидируя line=0 — такой ввод отвергнут Feed/RestoreLineCounter.
func NewLineCounter(line, start uint64) *LineCounter {
	return &LineCounter{state: LineState{Line: line, LineStart: start, NextRaw: start}}
}

// State возвращает копию LineState с raw offsets и pending CR.
// Caller владеет копией; source/decoder version фиксируется отдельно.
func (c *LineCounter) State() LineState { return c.state }

// RestoreLineCounter принимает state с Line≥1, упорядоченными raw offsets
// и согласованным PendingCR/Finished. Возвращает счётчик либо document.ErrInvalid;
// исходные bytes не читает и не подтверждает совпадение версии источника.
func RestoreLineCounter(state LineState) (*LineCounter, error) {
	if state.Line == 0 || state.LineStart > state.NextRaw || state.PendingCR && (state.Finished || state.CRStart < state.LineStart || state.CREnd != state.NextRaw || state.CRStart >= state.CREnd) || !state.PendingCR && (state.CRStart != 0 || state.CREnd != 0) {
		return nil, document.ErrInvalid
	}
	return &LineCounter{state: state}, nil
}

// ending checked-арифметикой завершает один терминатор и переносит LineStart/Line, снимая CR carry.
func (c *LineCounter) ending(kind document.EOL, start, end uint64) (LineEnding, error) {
	next, err := document.Add64(c.state.Line, 1)
	if err != nil {
		return LineEnding{}, err
	}
	ending := LineEnding{Line: c.state.Line, LineStart: c.state.LineStart, TerminatorStart: start, NextLineStart: end, Kind: kind}
	c.state.Line = next
	c.state.LineStart = end
	c.state.PendingCR = false
	c.state.CRStart = 0
	c.state.CREnd = 0
	return ending, nil
}

// Feed принимает следующий проверенный DecodedRune value с непрерывными raw
// координатами. Возвращает LineEnding, флаг наличия завершённого EOL и ошибку
// границ/состояния/overflow. CR откладывается до следующего scalar для CRLF;
// части Unicode/терминатора через границы порций не создают ложные строки.
func (c *LineCounter) Feed(value DecodedRune) (LineEnding, bool, error) {
	if c.state.Finished || c.state.Line == 0 || value.RawStart != c.state.NextRaw || value.RawEnd <= value.RawStart || !utf8.ValidRune(value.Value) {
		return LineEnding{}, false, document.ErrInvalid
	}
	c.state.NextRaw = value.RawEnd
	var completed LineEnding
	var err error
	hasEnding := false
	if c.state.PendingCR {
		if value.Value == '\n' {
			completed, err = c.ending(document.CRLF, c.state.CRStart, value.RawEnd)
			return completed, err == nil, err
		}
		completed, err = c.ending(document.CR, c.state.CRStart, c.state.CREnd)
		if err != nil {
			return LineEnding{}, false, err
		}
		hasEnding = true
	}
	if value.Value == '\r' {
		c.state.PendingCR = true
		c.state.CRStart = value.RawStart
		c.state.CREnd = value.RawEnd
	} else if value.Value == '\n' {
		completed, err = c.ending(document.LF, value.RawStart, value.RawEnd)
		hasEnding = err == nil
	}
	return completed, hasEnding, err
}

// Finish без параметров завершает поток и выдаёт оставшийся одиночный CR.
// Возвращает LineEnding/флаг/ошибку; отсутствие pending CR даёт false,nil,
// не создавая искусственный финальный EOL. Повторный Finish/Feed запрещён.
func (c *LineCounter) Finish() (LineEnding, bool, error) {
	if c.state.Finished || c.state.Line == 0 {
		return LineEnding{}, false, document.ErrInvalid
	}
	c.state.Finished = true
	if !c.state.PendingCR {
		return LineEnding{}, false, nil
	}
	ending, err := c.ending(document.CR, c.state.CRStart, c.state.CREnd)
	return ending, err == nil, err
}
