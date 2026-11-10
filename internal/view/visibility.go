package view

import (
	"git.drblez.ru/drblez/uniedit/internal/document"
)

// VisibilityPageLines — число исходных строк одной дисковой bitmap страницы.
const VisibilityPageLines uint64 = 65536

// VisibilityCacheLimit ограничивает удаляемый RAM кэш, не число строк/страниц.
const VisibilityCacheLimit uint64 = 8 << 20

// VisibilityHeaderBytes — версия/identity/boundaries заголовка derived файла.
const VisibilityHeaderBytes uint64 = 128

// VisibilityKind различает сжатые All/None и ограниченную bitmap страницу.
type VisibilityKind uint8

const (
	// VisibilityAll делает все Count исходных строк видимыми без bitmap.
	VisibilityAll VisibilityKind = 1
	// VisibilityNone не содержит видимых строк и не означает пустой документ.
	VisibilityNone VisibilityKind = 2
	// VisibilityBitmap хранит один bit на исходную строку, LSB первым.
	VisibilityBitmap VisibilityKind = 3
)

// VisibilityIdentity закрепляет generation только за одной полной версией root.
type VisibilityIdentity struct {
	// FilterID/Generation ненулевые, повтор/перестройка не переиспользуют generation.
	FilterID, Generation uint64
	// RootID/Revision связывают маску с исходными координатами, не native индексами.
	RootID   document.RootID
	Revision document.Revision
}

// VisibilityPage хранит ≤65536 строк одного source/root; Bits не включает весь файл.
type VisibilityPage struct {
	// Generation относится к одному VisibilityIdentity.
	Generation uint64
	// FirstSourceLine — исходный uint64 номер с 1, Count — длина данной страницы.
	FirstSourceLine uint64
	Count           uint32
	// Kind разрешает сжатые uniform страницы без Bits.
	Kind VisibilityKind
	// VisibleCount/PrefixVisibleCount — точные counts в странице и перед ней.
	VisibleCount, PrefixVisibleCount uint64
	// Bits содержит ceil(Count/8) bytes только для Bitmap; padding bits нулевые.
	Bits []byte
}

// VisibilityStats описывает bounded кэш и полный логический объём дисковых файлов.
type VisibilityStats struct {
	// Lines/Visible/Pages — uint64 исходные totals, включая нулевую видимость.
	Lines, Visible, Pages uint64
	// CacheBytes не превышает VisibilityCacheLimit; DiskBytes не является RAM.
	CacheBytes, DiskBytes uint64
}
