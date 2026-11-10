package search

import (
	"context"
	"math"
	"regexp"
	"regexp/syntax"
	"unicode/utf8"
)

// compileRegexp отдельно допускает дерево разбора и развёрнутую программу.
// Ограничение повторов — семантика stdlib, а не предел размера входной строки.
func (m *Matcher) compileRegexp(ctx context.Context) error {
	pattern, plan, parseRelease, err := parseRegexp(ctx, m.request, m.admit)
	if err != nil {
		return err
	}
	defer parseRelease()
	// Запас включает дерево Simplify, instructions, one-pass/bitstate, rune ranges
	// и экземпляры движка; текущие результаты резервируются независимо на строку.
	release, err := m.admit(ctx, plan.ProgramBytes)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrInvalid
	}
	expression, err := regexp.Compile(pattern)
	if err != nil {
		release()
		return ErrInvalid
	}
	if err = ctx.Err(); err != nil {
		release()
		return err
	}
	m.expression, m.release = expression, release
	return nil
}

// regexpUnits считает сверху развёрнутые узлы и rune-диапазоны, проверяя
// арифметику до умножения Repeat. Общая стоимость O(размер дерева образца).
func regexpUnits(node *syntax.Regexp) (uint64, error) {
	units := uint64(len(node.Rune)) + 4
	for _, sub := range node.Sub {
		n, err := regexpUnits(sub)
		if err != nil || n > math.MaxUint64-units {
			return 0, ErrResource
		}
		units += n
	}
	if node.Op == syntax.OpRepeat {
		count := node.Max
		if count < 0 {
			count = node.Min + 1
		}
		multiplier := uint64(max(1, count))
		if units > math.MaxUint64/multiplier {
			return 0, ErrResource
		}
		units *= multiplier
	}
	return units, nil
}

// scanRegexp материализует ровно один вызов FindAllSubmatchIndex внутри gate.
// Худшая оценка времени O(P*n*r), а не линейная: R-05 измеряется отдельно.
// До вызова допускается максимум n+1 совпадений и все captures, с запасом на
// геометрическое расширение []slice. Нехватка RAM отвергает всю строку заранее.
func (m *Matcher) scanRegexp(ctx context.Context, text []byte, gate ComputeGate, emit func(LineMatch) error) error {
	if gate == nil {
		return ErrInvalid
	}
	groups := uint64(m.expression.NumSubexp() + 1)
	if groups > (math.MaxUint64-48)/32 {
		return ErrResource
	}
	perMatch := uint64(48) + groups*32
	count := uint64(len(text)) + 1
	if count > (math.MaxUint64-65536)/perMatch {
		return ErrResource
	}
	release, err := m.admit(ctx, count*perMatch+65536)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrInvalid
	}
	defer release()
	// Строка — проекция и может содержать недопустимые байты: Go regexp
	// сопоставляет каждый из них как отдельный символ, границы совпадения внутри
	// тройки UTF-16 привязывает LineMapper.
	var matches [][]int
	err = gate.RunRegexp(ctx, func() error {
		matches = m.expression.FindAllSubmatchIndex(text, -1)
		return nil
	})
	if err != nil {
		return err
	}
	captures := make([]Capture, groups)
	for _, indices := range matches {
		if err = ctx.Err(); err != nil {
			return err
		}
		start, end := indices[0], indices[1]
		if m.request.WholeWord && !regexpWordBoundary(text, start, end) {
			continue
		}
		for i := range captures {
			captures[i] = Capture{Start: indices[2*i], End: indices[2*i+1]}
		}
		if err = emit(LineMatch{Match: Match{Start: uint64(start), End: uint64(end)}, Captures: captures}); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// regexpWordBoundary использует Unicode L/N/M/_, а не ASCII семантику \b.
func regexpWordBoundary(text []byte, start, end int) bool {
	if start > 0 {
		r, _ := utf8.DecodeLastRune(text[:start])
		if word(r) {
			return false
		}
	}
	if end < len(text) {
		r, _ := utf8.DecodeRune(text[end:])
		if word(r) {
			return false
		}
	}
	return true
}
