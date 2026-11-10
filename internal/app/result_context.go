package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/result"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// resultNeighbours показывает только 2+2 bounded previews подтверждённой версии.
// Закрытый/изменённый источник даёт явную недоступность без замены старой выдачи.
func (o *desktopOwner) resultNeighbours(ctx context.Context, request qt.ResultsRequest) error {
	if o.searches == nil {
		return ErrInvalid
	}
	destination, err := o.searches.navigation(ctx, request)
	if err != nil {
		return err
	}
	row := destination.row
	provider := func(ctx context.Context, row result.ResultRow, before, after uint64, emit func(result.ContextLine) error) error {
		r := o.records[row.Version.DocumentID]
		if r == nil {
			return result.ErrStaleContext
		}
		state := r.source.Document.Snapshot()
		if state.RootID != row.Version.RootID || state.Revision != row.Version.Revision {
			return result.ErrStaleContext
		}
		return o.withStructuredInput(ctx, r, func(input io.Reader) error {
			reader := bufio.NewReaderSize(input, 8192)
			first := row.SourceLine - min(before, row.SourceLine-1)
			last := row.SourceLine + after
			line := uint64(1)
			var text strings.Builder
			truncated := false
			pending := false
			finish := func() error {
				if line >= first && line != row.SourceLine {
					if err := emit(result.ContextLine{Line: line, Version: row.Version, Text: []byte(text.String()), Truncated: truncated}); err != nil {
						return err
					}
				}
				text.Reset()
				truncated = false
				line++
				return nil
			}
			for line <= last {
				if err := ctx.Err(); err != nil {
					return err
				}
				ch, _, err := reader.ReadRune()
				if err == io.EOF {

					return finish()
				}
				if err != nil {
					return err
				}
				if pending {
					pending = false
					if ch == '\n' {
						continue
					}
				}
				if ch == '\r' || ch == '\n' {
					if err = finish(); err != nil {
						return err
					}
					pending = ch == '\r'
					continue
				}
				if line >= first && line != row.SourceLine {
					if text.Len()+utf8.RuneLen(ch) <= result.PreviewBytes {
						text.WriteRune(ch)
					} else {
						truncated = true
					}
				}
			}
			return nil
		})
	}
	lines, err := result.Neighbours(ctx, row, 2, 2, provider)
	var text strings.Builder
	if errors.Is(err, result.ErrStaleContext) {
		text.WriteString("Соседи недоступны: исходная версия закрыта или изменилась.")
		err = nil
	} else if err != nil {
		return err
	} else {
		fmt.Fprintf(&text, "Исходная строка %d; соседи той же версии:\n", row.SourceLine)
		for _, line := range lines {
			fmt.Fprintf(&text, "%d: %s", line.Line, line.Text)
			if line.Truncated {
				text.WriteString(" … (сокращено)")
			}
			text.WriteByte('\n')
		}
	}
	data, err := json.Marshal(map[string]string{"id": strconv.FormatUint(request.ID, 10), "generation": strconv.FormatUint(request.Generation, 10), "text": text.String()})
	if err != nil {
		return err
	}
	_, err = o.client.Call(ctx, qt.Request{Kind: qt.ResultContextCommand}, data)
	return err
}
