package app

import (
	"context"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/highlight"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// desktopStyleSegment описывает один visible root span без копии текста.
type desktopStyleSegment struct {
	span  document.DocRange
	bytes uint64
}

// applyFilteredStyles берёт роли из того же verified полного baseline, пропуская
// hidden gaps. UTF-16/legacy/mixed root префикс считается одним потоком до первого
// span и затем только по gaps, без повторного прохода всего префикса на каждую строку.
func (s *desktopStyles) applyFilteredStyles(ctx context.Context, job *desktopStyleJob, rolesFile *worker.RemoteFile, total uint64, begin document.DocPosition, utf8Raw bool, root *document.Root, stream func(document.DocRange, func([]byte) error) error) error {
	cursor := begin
	global, native := uint64(0), uint64(0)
	buffer := make([]byte, 64<<10)
	for _, segment := range job.segments {
		if cursor != segment.span.Start {
			if utf8Raw {
				first, last := cursor.Offset, segment.span.Start.Offset
				if root != nil {
					var err error
					first, err = root.StoredOffsetOf(ctx, cursor)
					if err != nil {
						return err
					}
					last, err = root.StoredOffsetOf(ctx, segment.span.Start)
					if err != nil {
						return err
					}
				}
				if first > last {
					return document.ErrStale
				}
				var err error
				global, err = document.Add64(global, last-first)
				if err != nil {
					return err
				}
			} else {
				if err := stream(document.DocRange{Start: cursor, End: segment.span.Start}, func(p []byte) error { var e error; global, e = document.Add64(global, uint64(len(p))); return e }); err != nil {
					return err
				}
			}
		}
		if global > total || segment.bytes > total-global {
			return document.ErrStale
		}
		for offset := uint64(0); offset < segment.bytes; {
			count := min(uint64(len(buffer)), segment.bytes-offset)
			if err := styleRead(ctx, rolesFile, buffer[:count], global+offset); err != nil {
				return err
			}
			for i := range buffer[:count] {
				buffer[i] = byte(highlight.RoleOf(job.language, buffer[i]))
			}
			req := job.binding
			req.Kind = qt.StyleRolesCommand
			req.Arg0 = native + offset
			if _, err := s.client.Call(ctx, req, buffer[:count]); err != nil {
				return err
			}
			offset += count
		}
		native += segment.bytes
		global += segment.bytes
		cursor = segment.span.End
	}
	if native != job.length {
		return document.ErrStale
	}
	return nil
}
