package structured

import (
	"context"
	"errors"
	"math"
	"unicode/utf8"
)

// jsonMatcher хранит только буквальный UTF-8 шаблон и KMP prefix таблицу.
type jsonMatcher struct {
	pattern          string
	prefix           []int
	query            JSONQuery
	at               int
	enabled, matched bool
	release          func()
}

// newJSONMatcher допускает весь автомат до выделения prefix таблицы.
func newJSONMatcher(ctx context.Context, q *JSONQuery, admit Admission) (*jsonMatcher, error) {
	if q.Pattern == "" || !utf8.ValidString(q.Pattern) || (!q.Keys && !q.Values) || uint64(len(q.Pattern)) > (math.MaxUint64-1024)/16 {
		return nil, errors.New("структура: неверный запрос")
	}
	release, err := admit(ctx, uint64(len(q.Pattern))*16+1024)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, errors.New("структура: нет допуска запроса")
	}
	m := &jsonMatcher{pattern: q.Pattern, query: *q, release: release, prefix: make([]int, len(q.Pattern))}
	for i := 1; i < len(q.Pattern); i++ {
		if i%4096 == 0 {
			if err = ctx.Err(); err != nil {
				release()
				return nil, err
			}
		}
		j := m.prefix[i-1]
		for j > 0 && q.Pattern[i] != q.Pattern[j] {
			j = m.prefix[j-1]
		}
		if q.Pattern[i] == q.Pattern[j] {
			j++
		}
		m.prefix[i] = j
	}
	return m, nil
}

// reset начинает отдельную лексему с выбранной ролью key/value.
func (m *jsonMatcher) reset(key bool) {
	m.at = 0
	m.matched = false
	m.enabled = key && m.query.Keys || !key && m.query.Values
}

// feedRune принимает одну декодированную rune без создания полной строки.
func (m *jsonMatcher) feedRune(r rune) {
	if !m.enabled || m.matched {
		return
	}
	var data [utf8.UTFMax]byte
	n := utf8.EncodeRune(data[:], r)
	for _, b := range data[:n] {
		for m.at > 0 && b != m.pattern[m.at] {
			m.at = m.prefix[m.at-1]
		}
		if b == m.pattern[m.at] {
			m.at++
		}
		if m.at == len(m.pattern) {
			m.matched = true
			return
		}
	}
}

// close освобождает единственный lease автомата.
func (m *jsonMatcher) close() { m.release() }
