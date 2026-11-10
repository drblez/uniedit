package source

import (
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// utf16Triple возвращает число начальных байтов text, совпадающих с тройкой
// проекции недопустимой единицы UTF-16 (ED A0–BF 80–BF — одиночный суррогат,
// E0 80–83 80–BF — нечётный последний байт), и raw-ширину этой единицы: 2 или 1.
// Оба набора не пересекаются ни между собой, ни с корректным UTF-8.
func utf16Triple(text []byte) (matched int, raw uint64) {
	if len(text) == 0 {
		return 0, 0
	}
	low, high := byte(0x80), byte(0x83)
	switch text[0] {
	case 0xed:
		low, high, raw = 0xa0, 0xbf, 2
	case 0xe0:
		raw = 1
	default:
		return 0, 0
	}
	matched = 1
	if len(text) > 1 && text[1] >= low && text[1] <= high {
		matched = 2
		if len(text) > 2 && text[2] >= 0x80 && text[2] <= 0xbf {
			matched = 3
		}
	}
	return matched, raw
}

// NextUnit возвращает длину size первой единицы проекции text и число raw байтов,
// которые эта единица занимает в encoding. size == 0 означает, что для решения
// нужно дочитать следующие байты; так бывает только при !final. При final конец
// text считается концом данных. Корректный символ даёт ширину EncodedRuneBytes;
// недопустимый байт UTF-8 — 1; тройка UTF-16 — 2 (суррогат) или 1 (нечётный
// байт); байт legacy, не определённый в таблице, — 1. Недопустимый байт вне
// тройки UTF-16 и определённый в таблице legacy байт дают ErrUnrepresentable,
// пустой text при final — ErrInvalidEncoding.
func NextUnit(encoding document.Encoding, text []byte, final bool) (size int, raw uint64, err error) {
	if len(text) == 0 {
		if final {
			return 0, 0, ErrInvalidEncoding
		}
		return 0, 0, nil
	}
	if encoding == document.UTF16LE || encoding == document.UTF16BE {
		matched, width := utf16Triple(text)
		if matched == 3 {
			return 3, width, nil
		}
		if !final && matched == len(text) {
			return 0, 0, nil
		}
	}
	if !final && !utf8.FullRune(text) {
		return 0, 0, nil
	}
	value, size := utf8.DecodeRune(text)
	if value != utf8.RuneError || size != 1 {
		raw, err = EncodedRuneBytes(encoding, value)
		if err != nil {
			return 0, 0, err
		}
		return size, raw, nil
	}
	switch encoding {
	case document.UTF8:
		return 1, 1, nil
	case document.UTF16LE, document.UTF16BE:
		return 0, 0, ErrUnrepresentable
	}
	mapping := legacyMap(encoding)
	if mapping == nil {
		return 0, 0, ErrInvalidEncoding
	}
	if mapping.DecodeByte(text[0]) != utf8.RuneError {
		return 0, 0, ErrUnrepresentable
	}
	return 1, 1, nil
}

// UnitBoundary возвращает наибольшую границу единицы проекции text, не большую n
// (0 ≤ n ≤ len(text)). Граница ищется не дальше 3 байтов назад: позиция строго
// внутри корректной последовательности UTF-8, а для UTF-16 и внутри тройки,
// сдвигается к её началу; любая иная позиция, в том числе рядом с недопустимыми
// байтами, уже граница. Байты после n учитываются, конец text считается концом
// данных, поэтому окно должно содержать до 3 байтов перед n и после n.
func UnitBoundary(encoding document.Encoding, text []byte, n int) int {
	for start := n - 1; start >= 0 && start >= n-3; start-- {
		size := 0
		if encoding == document.UTF16LE || encoding == document.UTF16BE {
			if matched, _ := utf16Triple(text[start:]); matched == 3 {
				size = 3
			}
		}
		if size == 0 {
			value, width := utf8.DecodeRune(text[start:])
			if value == utf8.RuneError && width == 1 {
				continue
			}
			size = width
		}
		// Первое найденное назад начало единицы единственно: начало корректной
		// последовательности или тройки не бывает байтом продолжения.
		if start+size > n {
			return start
		}
		return n
	}
	return n
}
