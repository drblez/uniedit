package result

import (
	"context"
	"errors"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// PreviewBytes ограничивает только экранный фрагмент, не исходную строку/совпадения.
const PreviewBytes = 512

// PreviewHighlight адресует UTF-8 bytes внутри экранного Text.
type PreviewHighlight struct {
	// Start/End — полуоткрытые координаты; пустое совпадение допускается.
	Start, End uint32
}

// Preview содержит только ограниченный экранный фрагмент immutable ResultRow.
type Preview struct {
	// Text — байты проекции строки без замены недопустимых байтов на U+FFFD:
	// native-часть показывает их блоками xHH. Фрагмент заканчивается на границе
	// единицы проекции UTF-8, поэтому корректная последовательность не разорвана.
	Text []byte
	// Truncated явно сообщает наличие текста за пределами фрагмента.
	Truncated bool
	// Highlights относятся только к Text; все диапазоны остаются в RangesRef.
	Highlights []PreviewHighlight
}

// ReadPreview читает первые ≤PreviewBytes bytes строки row и только необходимые
// для них диапазоны. ctx ограничивает I/O. Возвращает экранные данные либо ошибку
// CRC/координат; длинная строка и миллионы совпадений целиком не материализуются.
func (s *Store) ReadPreview(ctx context.Context, row ResultRow) (Preview, error) {
	var preview Preview
	count := min(row.PayloadRef.Length, uint64(PreviewBytes))
	// Payload — байты проекции и может содержать недопустимые байты, поэтому
	// фрагмент режется по UnitBoundary, а не по utf8.Valid. До 3 байтов после
	// предела читаются, чтобы корректная последовательность, разорванная пределом,
	// отрезалась целиком, а не показывалась как недопустимые байты.
	read := min(row.PayloadRef.Length, count+utf8.UTFMax-1)
	preview.Text = make([]byte, 0, int(read))
	if err := s.ReadPayload(ctx, row.PayloadRef, 0, read, func(data []byte) error { preview.Text = append(preview.Text, data...); return nil }); err != nil {
		return Preview{}, err
	}
	preview.Text = preview.Text[:source.UnitBoundary(document.UTF8, preview.Text, int(count))]
	preview.Truncated = uint64(len(preview.Text)) < row.PayloadRef.Length
	maxHighlights := utf8.RuneCount(preview.Text) + 1
	end := errors.New("граница экранного фрагмента")
	// RunePosition — номер символа от начала строки; известный global UTF-8
	// offset сам по себе не даёт начало строки при отсутствии полного индекса.
	column, offset := uint64(0), 0
	for first := uint64(0); first < row.MatchRangesRef.Count; {
		count := uint32(min(uint64(MaxBatchRows), row.MatchRangesRef.Count-first))
		err := s.ReadRangePage(ctx, row.MatchRangesRef, first, count, func(hit MatchRange) error {
			if !hit.RunePosition.Known || !hit.UTF8Start.Known || !hit.UTF8End.Known {
				return end
			}
			if hit.RunePosition.Value < column {
				return ErrCorrupt
			}
			for column < hit.RunePosition.Value && offset < len(preview.Text) {
				_, n := utf8.DecodeRune(preview.Text[offset:])
				offset += n
				column++
			}
			if column < hit.RunePosition.Value {
				return end
			}
			width := hit.UTF8End.Value - hit.UTF8Start.Value
			if offset == len(preview.Text) && preview.Truncated && width != 0 {
				return end
			}
			if len(preview.Highlights) >= maxHighlights {
				return ErrCorrupt
			}
			last := uint64(offset) + min(width, uint64(len(preview.Text)-offset))
			// Display end может попасть внутрь rune только при клипе; Preview Text
			// заканчивается полным символом, original match endpoints тоже полные.
			preview.Highlights = append(preview.Highlights, PreviewHighlight{Start: uint32(offset), End: uint32(last)})
			return nil
		})
		if errors.Is(err, end) {
			break
		}
		if err != nil {
			return Preview{}, err
		}
		first += uint64(count)
	}
	return preview, nil
}
