// Package search выполняет потоковый поиск по UTF-8 снимку текущего документа.
// Память зависит от образца, а не размера документа; индекс не обязателен.
package search

import (
	"context"
	"errors"
	"math"
	"unicode"
	"unicode/utf8"
)

// ErrInvalid означает пустой/неверный образец, malformed UTF-8 или неверный контракт потока.
var ErrInvalid = errors.New("неверные данные локального поиска")

// Request задаёт буквальный поиск без нормализации или скрытого перехода к началу.
type Request struct {
	// Pattern — непустая корректная UTF-8 строка; память KMP пропорциональна числу её символов.
	Pattern string
	// CaseSensitive включает точное сравнение; иначе используется Unicode SimpleFold.
	CaseSensitive bool
	// WholeWord требует границы Unicode букв, цифр, marks и подчёркивания с обеих сторон.
	WholeWord bool
	// From — минимальная глобальная UTF-8 позиция начала совпадения, в bytes с нуля.
	From uint64
}

// Match содержит полуоткрытый диапазон исходного, а не folded UTF-8 потока.
type Match struct {
	// Start — byte offset первого символа, с нуля.
	Start uint64
	// End — byte offset после последнего символа.
	End uint64
}

// fold выбирает канонического представителя конечного SimpleFold цикла.
func fold(r rune) rune {
	best := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		if next < best {
			best = next
		}
	}
	return best
}

// word определяет составляющие слова без зависимости от локали ОС.
func word(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

// Scan находит в том числе перекрывающиеся буквальные совпадения за O(n+m).
// ctx проверяется при каждой порции и не реже 1024 символов. stream синхронно
// передаёт произвольно нарезанные UTF-8 bytes через emit и прекращает работу при
// его ошибке. request задаёт образец/границы, match получает исходные byte ranges;
// данные callback не заимствуются после возврата. Возвращает ошибки контекста,
// входного потока/UTF-8 либо match без подмены их успешным неполным результатом.
func Scan(ctx context.Context, stream func(func([]byte) error) error, request Request, match func(Match) error) error {
	if ctx == nil || stream == nil || match == nil || request.Pattern == "" || !utf8.ValidString(request.Pattern) {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pattern := []rune(request.Pattern)
	if !request.CaseSensitive {
		for i, r := range pattern {
			pattern[i] = fold(r)
		}
	}
	prefix := make([]int, len(pattern))
	for i, j := 1, 0; i < len(pattern); i++ {
		for j > 0 && pattern[i] != pattern[j] {
			j = prefix[j-1]
		}
		if pattern[i] == pattern[j] {
			j++
		}
		prefix[i] = j
	}
	starts := make([]uint64, len(pattern))
	leftWords := make([]bool, len(pattern))
	var offset, index uint64
	var matched int
	var previousWord bool
	var pending *Match
	var tail [utf8.UTFMax]byte
	var used int
	consume := func(r rune, n int) error {
		if index%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if offset > math.MaxUint64-uint64(n) {
			return ErrInvalid
		}
		if pending != nil {
			if !word(r) {
				if err := match(*pending); err != nil {
					return err
				}
			}
			pending = nil
		}
		slot := index % uint64(len(pattern))
		starts[slot] = offset
		leftWords[slot] = previousWord
		ch := r
		if !request.CaseSensitive {
			ch = fold(r)
		}
		for matched > 0 && ch != pattern[matched] {
			matched = prefix[matched-1]
		}
		if ch == pattern[matched] {
			matched++
		}
		if matched == len(pattern) {
			first := (index + 1 - uint64(len(pattern))) % uint64(len(pattern))
			m := Match{Start: starts[first], End: offset + uint64(n)}
			if m.Start >= request.From && (!request.WholeWord || !leftWords[first]) {
				if request.WholeWord {
					pending = &m
				} else if err := match(m); err != nil {
					return err
				}
			}
			matched = prefix[matched-1]
		}
		previousWord = word(r)
		offset += uint64(n)
		index++
		return nil
	}
	var inputError error
	emit := func(data []byte) error {
		if inputError != nil {
			return inputError
		}
		fail := func(err error) error { inputError = err; return err }
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		for len(data) > 0 || used > 0 {
			if used > 0 {
				for used < utf8.UTFMax && !utf8.FullRune(tail[:used]) && len(data) > 0 {
					tail[used] = data[0]
					used++
					data = data[1:]
				}
				if !utf8.FullRune(tail[:used]) {
					break
				}
				r, n := utf8.DecodeRune(tail[:used])
				if r == utf8.RuneError && n == 1 {
					return fail(ErrInvalid)
				}
				if err := consume(r, n); err != nil {
					return fail(err)
				}
				copy(tail[:], tail[n:used])
				used -= n
				continue
			}
			if !utf8.FullRune(data) {
				used = copy(tail[:], data)
				break
			}
			r, n := utf8.DecodeRune(data)
			if r == utf8.RuneError && n == 1 {
				return fail(ErrInvalid)
			}
			if err := consume(r, n); err != nil {
				return fail(err)
			}
			data = data[n:]
		}
		return nil
	}
	err := stream(emit)
	if err != nil {
		return err
	}
	if inputError != nil {
		return inputError
	}
	if used != 0 {
		return ErrInvalid
	}
	if pending != nil {
		return match(*pending)
	}
	return ctx.Err()
}
