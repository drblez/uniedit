package source

import (
	"git.drblez.ru/drblez/uniedit/internal/document"
	"unicode/utf8"
)

type LineState struct {
	Line, LineStart, NextRaw, CRStart, CREnd uint64
	PendingCR, Finished                      bool
}
type LineEnding struct {
	Line, LineStart, TerminatorStart, NextLineStart uint64
	Kind                                            document.EOL
}
type LineCounter struct{ state LineState }

func NewLineCounter(line, start uint64) *LineCounter {
	return &LineCounter{state: LineState{Line: line, LineStart: start, NextRaw: start}}
}
func (c *LineCounter) State() LineState { return c.state }
func RestoreLineCounter(state LineState) (*LineCounter, error) {
	if state.Line == 0 || state.LineStart > state.NextRaw || state.PendingCR && (state.Finished || state.CRStart < state.LineStart || state.CREnd != state.NextRaw || state.CRStart >= state.CREnd) || !state.PendingCR && (state.CRStart != 0 || state.CREnd != 0) {
		return nil, document.ErrInvalid
	}
	return &LineCounter{state: state}, nil
}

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
