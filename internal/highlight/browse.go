package highlight

import (
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"math"
)

// BrowseSnapshot закрепляет SourceRoot для удаляемого цвета, без автономной базы.
// Версия/кодировка являются частью допуска; незавершённый live EOF не готов к lex.
type BrowseSnapshot struct {
	// Version — точный descriptor snapshot; путь не считается идентичностью.
	Version source.SourceVersion
	// Format — strict кодировка/BOM источника, без нормализации EOL.
	Format document.Format
	// ReadableBytes — полный scalar prefix без BOM; Unknown означает весь текст.
	ReadableBytes document.Count
}

// UTF8Upper оценивает полный UTF-8 peak для s до копирования/лексера.
// Возвращает естественный upper bound либо invalid/overflow; это admission
// необязательного цвета, размер документа и область поиска не ограничиваются.
func (s BrowseSnapshot) UTF8Upper() (uint64, error) {
	if s.Version.Validate() != nil || s.Format.Validate() != nil || s.ReadableBytes.Validate() != nil {
		return 0, ErrInvalid
	}
	preamble, err := source.Preamble(s.Format)
	if err != nil || s.Version.Size < uint64(len(preamble)) {
		return 0, ErrInvalid
	}
	size := s.Version.Size - uint64(len(preamble))
	if s.ReadableBytes.Known && s.ReadableBytes.Value != size {
		return 0, ErrNotReady
	}
	factor := uint64(3)
	if s.Format.Encoding == document.UTF8 {
		factor = 1
	} else if s.Format.Encoding == document.UTF16LE || s.Format.Encoding == document.UTF16BE {
		factor = 2
	}
	if size > math.MaxUint64/factor {
		return 0, document.ErrOverflow
	}
	return size * factor, nil
}
