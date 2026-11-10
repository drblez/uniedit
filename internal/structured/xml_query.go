package structured

import (
	"unicode/utf8"
)

// xmlTextQuery сохраняет один логический text node через соседние CharData/CDATA.
// KMP не материализует объединённый текст; source span включает исходную разметку
// между частями. Один event отмечает совпадение в одном логическом текстовом узле.
type xmlTextQuery struct {
	matcher          *jsonMatcher
	start            Position
	active, reported bool
}

// reset завершает текстовый узел при границе разметки элемента/comment/PI.
func (q *xmlTextQuery) reset() { q.active = false; q.reported = false; q.matcher.reset(false) }

// feed принимает decoded bytes и границы исходного текущего CharData.
func (q *xmlTextQuery) feed(value []byte, start, end Position) (Position, bool) {
	if !q.active {
		q.start = start
		q.active = true
		q.reported = false
		q.matcher.reset(false)
	}
	for len(value) > 0 {
		r, n := utf8.DecodeRune(value)
		q.matcher.feedRune(r)
		value = value[n:]
	}
	matched := q.matcher.matched && !q.reported
	if matched {
		q.reported = true
	}
	return q.start, matched
}
