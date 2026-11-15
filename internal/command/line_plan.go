package command

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
)

// LineMark задаёт введённый Text в поле исходной строки Line (с единицы).
type LineMark struct {
	Line uint64
	Text string
}

// LineRange задаёт включительный диапазон исходных строк First..Last.
type LineRange struct{ First, Last uint64 }

// LineSegment задаёт источник First..Last, Repeat копий либо пустых записей Blank.
// Original отличает сохранённую/перенесённую identity от новых копий/пустых строк.
type LineSegment struct {
	First, Last, Repeat uint64
	Blank, Original     bool
}

// LineMeasure содержит длину диапазона без последнего EOL и длину последнего EOL.
// Caller выбирает одну систему bytes (UTF-8 либо encoded) для всех диапазонов.
type LineMeasure struct{ BodyBytes, EndingBytes uint64 }

// LinePlan — owned результат полной валидации исходного набора на одной версии.
// Segments рендерятся в порядке результата, Excluded/Touched адресуют исходные IDs.
// Records — число выходных логических записей, Mutates отделяет display-only набор.
type LinePlan struct {
	Segments          []LineSegment
	Excluded, Touched []LineRange
	Records           uint64
	Mutates           bool
	release           func()
}

// PlanLines проверяет весь набор marks относительно lines и допускает память до
// owned allocations. ctx отменяет подготовку; результат нужно Close. Ошибка не
// возвращает частичный план и не вызывает побочных действий.

// lineOperation — проверенное имя/count на исходной строке.
type lineOperation struct {
	line, count uint64
	kind        string
}

// lineInsertion вставляет segments перед исходной строкой before либо после EOF.
type lineInsertion struct {
	before   uint64
	end      bool
	segments []LineSegment
}

// ErrLinePlan — закрытая ошибка формы/пересечения/диапазона, без введённого текста.
var ErrLinePlan = errors.New("строковые команды: неверная форма, диапазон или конфликт меток")

// PlanLines принимает ctx, число исходных lines, заимствованный marks batch
// и admit памяти. Возвращает owned LinePlan одной frozen области либо ошибку
// грамматики/границ/пересечений/ресурса/контекста. Сначала валидирует весь набор,
// документ не меняет; plan caller закрывает после единого Prepare/Commit или отказа.
func PlanLines(ctx context.Context, lines uint64, marks []LineMark, admit Admission) (plan *LinePlan, failure error) {
	if ctx == nil || lines == 0 || admit == nil || len(marks) == 0 {
		return nil, ErrLinePlan
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if uint64(len(marks)) > (math.MaxUint64-4096)/2048 {
		return nil, ErrLinePlan
	}
	release, err := admit(ctx, uint64(len(marks))*2048+4096)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, ErrLinePlan
	}
	accepted := false
	defer func() {
		if !accepted {
			release()
		}
	}()
	p := &LinePlan{release: release}
	ops := make([]lineOperation, 0, len(marks))
	seen := make(map[uint64]bool, len(marks))
	for _, mark := range marks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if mark.Line == 0 || mark.Line > lines || seen[mark.Line] {
			return nil, ErrLinePlan
		}
		seen[mark.Line] = true
		kind, count, err := parseLineMark(ctx, mark.Text)
		if err != nil {
			return nil, err
		}
		ops = append(ops, lineOperation{line: mark.Line, kind: kind, count: count})
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].line < ops[j].line })
	var deletes []LineRange
	var insertions []lineInsertion
	var sources []LineSegment
	var repeated []LineRange
	pairs := map[string][]uint64{}
	var target *lineOperation
	after := func(line uint64, segments []LineSegment) lineInsertion {
		if line == lines {
			return lineInsertion{end: true, segments: segments}
		}
		return lineInsertion{before: line + 1, segments: segments}
	}
	for _, op := range ops {
		switch op.kind {
		case "DD", "CC", "MM", "XX", "RR":
			pairs[op.kind] = append(pairs[op.kind], op.line)
		case "A", "B":
			if target != nil {
				return nil, ErrLinePlan
			}
			copy := op
			target = &copy
		case "I":
			insertions = append(insertions, after(op.line, []LineSegment{{Blank: true, Repeat: op.count}}))
			p.Touched = append(p.Touched, LineRange{op.line, op.line})
			p.Mutates = true
		case "C", "M":
			if op.count > lines-op.line+1 {
				return nil, ErrLinePlan
			}
			span := LineRange{op.line, op.line + (op.count - 1)}
			sources = append(sources, LineSegment{First: span.First, Last: span.Last, Repeat: 1, Original: op.kind == "M"})
			p.Touched = append(p.Touched, span)
			p.Mutates = true
			if op.kind == "M" {
				deletes = append(deletes, span)
			}
		case "D":
			if op.count > lines-op.line+1 {
				return nil, ErrLinePlan
			}
			span := LineRange{op.line, op.line + (op.count - 1)}
			deletes = append(deletes, span)
			p.Touched = append(p.Touched, span)
			p.Mutates = true
		case "R":
			insertions = append(insertions, after(op.line, []LineSegment{{First: op.line, Last: op.line, Repeat: op.count}}))
			p.Touched = append(p.Touched, LineRange{op.line, op.line})
			p.Mutates = true
		case "X":
			if op.count > lines-op.line+1 {
				return nil, ErrLinePlan
			}
			p.Excluded = append(p.Excluded, LineRange{op.line, op.line + (op.count - 1)})
		}
	}
	for _, kind := range []string{"DD", "CC", "MM", "XX", "RR"} {
		rows := pairs[kind]
		if len(rows)%2 != 0 {
			return nil, ErrLinePlan
		}
		for i := 0; i < len(rows); i += 2 {
			span := LineRange{rows[i], rows[i+1]}
			switch kind {
			case "RR":
				insertions = append(insertions, after(span.Last, []LineSegment{{First: span.First, Last: span.Last, Repeat: 1}}))
				repeated = append(repeated, span)
				p.Touched = append(p.Touched, span)
				p.Mutates = true
			case "DD":
				deletes = append(deletes, span)
				p.Touched = append(p.Touched, span)
				p.Mutates = true
			case "XX":
				p.Excluded = append(p.Excluded, span)
			case "CC", "MM":
				sources = append(sources, LineSegment{First: span.First, Last: span.Last, Repeat: 1, Original: kind == "MM"})
				p.Touched = append(p.Touched, span)
				p.Mutates = true
				if kind == "MM" {
					deletes = append(deletes, span)
				}
			}
		}
	}
	if (len(sources) > 0) != (target != nil) {
		return nil, ErrLinePlan
	}
	if target != nil {
		sort.Slice(sources, func(i, j int) bool { return sources[i].First < sources[j].First })
		for _, source := range sources {
			if source.Original && target.line >= source.First && target.line <= source.Last {
				return nil, ErrLinePlan
			}
		}
		p.Touched = append(p.Touched, LineRange{target.line, target.line})
		if target.kind == "A" {
			insertions = append(insertions, after(target.line, sources))
		} else {
			insertions = append(insertions, lineInsertion{before: target.line, segments: sources})
		}
	}
	sort.Slice(deletes, func(i, j int) bool { return deletes[i].First < deletes[j].First })
	for i, d := range deletes {
		if i > 0 && deletes[i-1].Last >= d.First {
			return nil, ErrLinePlan
		}
		for _, op := range ops {
			if op.line < d.First || op.line > d.Last {
				continue
			}
			// Собственные парные границы разрешены, прочая метка в удалении неоднозначна.
			if (op.kind == "DD" || op.kind == "MM") && (op.line == d.First || op.line == d.Last) {
				continue
			}
			if (op.kind == "D" || op.kind == "M") && op.line == d.First {
				continue
			}
			return nil, ErrLinePlan
		}
		for _, source := range sources {
			if !source.Original && overlapLine(d, LineRange{source.First, source.Last}) {
				return nil, ErrLinePlan
			}
		}
		for _, span := range repeated {
			if overlapLine(d, span) {
				return nil, ErrLinePlan
			}
		}
	}
	for _, excluded := range p.Excluded {
		for _, touched := range p.Touched {
			if overlapLine(excluded, touched) {
				return nil, ErrLinePlan
			}
		}
	}
	sort.Slice(p.Excluded, func(i, j int) bool { return p.Excluded[i].First < p.Excluded[j].First })
	for i := 1; i < len(p.Excluded); i++ {
		if overlapLine(p.Excluded[i-1], p.Excluded[i]) {
			return nil, ErrLinePlan
		}
	}
	sort.SliceStable(insertions, func(i, j int) bool {
		a, b := insertions[i], insertions[j]
		if a.end != b.end {
			return !a.end
		}
		return a.before < b.before
	})
	for i := 1; i < len(insertions); i++ {
		a, b := insertions[i-1], insertions[i]
		if a.end == b.end && a.before == b.before {
			return nil, ErrLinePlan
		}
	}
	cursor := uint64(1)
	done := false
	di, ii := 0, 0
	keep := func(first, last uint64) {
		if first <= last {
			p.Segments = append(p.Segments, LineSegment{First: first, Last: last, Repeat: 1, Original: true})
		}
	}
	for !done {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		next := lines
		has := false
		if di < len(deletes) {
			next = deletes[di].First
			has = true
		}
		if ii < len(insertions) && !insertions[ii].end && (!has || insertions[ii].before < next) {
			next = insertions[ii].before
			has = true
		}
		if !has {
			keep(cursor, lines)
			break
		}
		if next < cursor {
			return nil, ErrLinePlan
		}
		if next > cursor {
			keep(cursor, next-1)
		}
		if ii < len(insertions) && !insertions[ii].end && insertions[ii].before == next {
			p.Segments = append(p.Segments, insertions[ii].segments...)
			ii++
		}
		cursor = next
		if di < len(deletes) && deletes[di].First == next {
			if deletes[di].Last == lines {
				done = true
			} else {
				cursor = deletes[di].Last + 1
			}
			di++
		}
	}
	for ; ii < len(insertions); ii++ {
		if !insertions[ii].end {
			return nil, ErrLinePlan
		}
		p.Segments = append(p.Segments, insertions[ii].segments...)
	}
	for _, segment := range p.Segments {
		count := uint64(1)
		if !segment.Blank {
			count = segment.Last - segment.First + 1
		}
		if segment.Repeat == 0 || count > math.MaxUint64/segment.Repeat {
			return nil, ErrLinePlan
		}
		count *= segment.Repeat
		if count > math.MaxUint64-p.Records {
			return nil, ErrLinePlan
		}
		p.Records += count
	}
	accepted = true
	return p, nil
}

// overlapLine сравнивает включительные ranges без last+1 переполнения.
func overlapLine(a, b LineRange) bool { return a.First <= b.Last && b.First <= a.Last }

// parseLineMark допускает имена ASCII и положительное число строк.
func parseLineMark(ctx context.Context, text string) (string, uint64, error) {
	text = strings.TrimSpace(text)
	i := 0
	for i < len(text) && ((text[i] >= 'a' && text[i] <= 'z') || (text[i] >= 'A' && text[i] <= 'Z')) {
		i++
	}
	if i == 0 || i > 2 {
		return "", 0, ErrLinePlan
	}
	kind := strings.ToUpper(text[:i])
	switch kind {
	case "I", "D", "R", "C", "M", "X":
	case "DD", "CC", "MM", "XX", "RR", "A", "B":
		if i != len(text) {
			return "", 0, ErrLinePlan
		}
		return kind, 1, nil
	default:
		return "", 0, ErrLinePlan
	}
	if i == len(text) {
		return kind, 1, nil
	}
	var count uint64
	for ; i < len(text); i++ {
		if i%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return "", 0, err
			}
		}
		b := text[i]
		if b < '0' || b > '9' || count > (math.MaxUint64-uint64(b-'0'))/10 {
			return "", 0, ErrLinePlan
		}
		count = count*10 + uint64(b-'0')
	}
	if count == 0 {
		return "", 0, ErrLinePlan
	}
	return kind, count, nil
}

// Measure вычисляет полный результат с checked арифметикой и вызывает space до
// записи/Commit. ending — bytes нового EOL, measure — lengths исходных диапазонов;
// ctx отменяет вычисление. Возвращает bytes либо overflow/ресурсную ошибку.
func (p *LinePlan) Measure(ctx context.Context, ending uint64, measure func(uint64, uint64) (LineMeasure, error), space func(context.Context, uint64) error) (uint64, error) {
	if ctx == nil || p == nil || p.release == nil || ending == 0 || measure == nil || space == nil {
		return 0, ErrLinePlan
	}
	var bytes uint64
	add := func(value uint64) error {
		if value > math.MaxUint64-bytes {
			return ErrLinePlan
		}
		bytes += value
		return nil
	}
	for i, segment := range p.Segments {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		m := LineMeasure{}
		var err error
		if !segment.Blank {
			m, err = measure(segment.First, segment.Last)
			if err != nil {
				return 0, err
			}
		}
		if m.EndingBytes == 0 {
			m.EndingBytes = ending
		}
		if segment.Repeat == 0 || m.BodyBytes > math.MaxUint64/segment.Repeat {
			return 0, ErrLinePlan
		}
		if err = add(m.BodyBytes * segment.Repeat); err != nil {
			return 0, err
		}
		separators := segment.Repeat
		if i == len(p.Segments)-1 {
			separators--
		}
		if separators > math.MaxUint64/m.EndingBytes {
			return 0, ErrLinePlan
		}
		if err = add(separators * m.EndingBytes); err != nil {
			return 0, err
		}
	}
	if err := space(ctx, bytes); err != nil {
		return 0, err
	}
	return bytes, ctx.Err()
}

// Close освобождает admission плана после использования, повторный вызов безопасен.
func (p *LinePlan) Close() {
	if p != nil && p.release != nil {
		p.release()
		p.release = nil
		p.Segments = nil
		p.Excluded = nil
		p.Touched = nil
	}
}

// ParseLineMark возвращает закрытое ASCII имя команды и положительный count.
// ctx отменяет длинный ввод, text — одно поле. Результат не меняет документ;
// неверная форма/overflow дают ErrLinePlan без текста пользователя в ошибке.
func ParseLineMark(ctx context.Context, text string) (kind string, count uint64, failure error) {
	if ctx == nil {
		return "", 0, ErrLinePlan
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	return parseLineMark(ctx, text)
}
