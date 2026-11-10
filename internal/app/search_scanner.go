package app

import (
	"context"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/search"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// SearchScanner связывает подготовку строк с единым literal/regexp matcher.
// Один экземпляр принадлежит coordinator и используется последовательно.
type SearchScanner struct {
	// literal удерживает только KMP образец; remote использует отдельный процесс.
	literal *search.Matcher
	remote  *worker.RemoteMatcher
	// scratch содержит одну текущую UTF-8 строку; файлом владеет вызывающий.
	scratch *worker.RemoteFile
	closed  bool
	// admit сохраняет общий parent/worker credit для плана replacement.
	admit search.Admission
}

// NewSearchScanner проверяет request до обхода области. Для regexp scratch и
// pattern — разные открытые writable Bulk cache files; pattern заполняется здесь
// порциями ≤64 КиБ. Для literal оба файла могут быть nil. admit допускает peak
// parent+worker перед аллокациями. Возвращает scanner либо ошибку допуска/синтаксиса/
// I/O; успешный scanner нужно Close, дескрипторы остаются у вызывающего.
func NewSearchScanner(ctx context.Context, request search.SearchRequest, scratch, pattern *worker.RemoteFile, admit search.Admission) (*SearchScanner, error) {
	if ctx == nil || admit == nil || request.Validate() != nil {
		return nil, search.ErrInvalid
	}
	s := &SearchScanner{scratch: scratch, admit: admit}
	if !request.Regexp {
		matcher, err := search.NewMatcher(ctx, request, admit)
		if err != nil {
			return nil, err
		}
		s.literal = matcher
		return s, nil
	}
	if scratch == nil || pattern == nil || scratch == pattern {
		return nil, search.ErrInvalid
	}
	release, err := admit(ctx, 64<<10)
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, search.ErrInvalid
	}
	// В памяти нет второй полной копии большого образца.
	for offset := 0; offset < len(request.Pattern); {
		end := min(len(request.Pattern), offset+64<<10)
		n, err := pattern.WriteAt(ctx, []byte(request.Pattern[offset:end]), int64(offset))
		if err != nil || n != end-offset {
			release()
			if err != nil {
				return nil, err
			}
			return nil, io.ErrShortWrite
		}
		offset = end
	}
	release()
	s.remote, err = worker.NewRemoteMatcher(ctx, request, scratch, pattern, admit)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// ScanLine читает всю line без EOL; emit получает UTF-8 диапазоны для search.Job.
// ctx управляет отменой. Literal читает поток без полной RAM копии; regexp
// публикует диапазоны после успешного terminal ответа worker. Ошибка не означает
// полноту строки, Job обязан AbortLine. PreparedLine заимствована до возврата.
func (s *SearchScanner) ScanLine(ctx context.Context, line search.PreparedLine, emit func(search.Match) error) error {
	if s == nil || s.closed || ctx == nil || emit == nil {
		return search.ErrInvalid
	}
	if s.literal != nil {
		return s.literal.ScanPrepared(ctx, line, emit)
	}
	return s.ScanCaptures(ctx, line, func(hit search.LineMatch) error { return emit(hit.Match) })
}

// ScanCaptures сопоставляет полную regexp строку без EOL через Bulk worker.
// ctx задаёт отмену/I/O deadline, line заимствована; emit получает все группы
// только после подтверждённого terminal ответа. Ошибка запрещает Commit замены.
func (s *SearchScanner) ScanCaptures(ctx context.Context, line search.PreparedLine, emit func(search.LineMatch) error) error {
	if s == nil || s.closed || ctx == nil || emit == nil {
		return search.ErrInvalid
	}
	if s.remote == nil || line.Bytes > math.MaxInt64 {
		return search.ErrResource
	}
	offset := uint64(0)
	err := line.Stream(ctx, func(data []byte) error {
		n, err := s.scratch.WriteAt(ctx, data, int64(offset))
		if err != nil {
			return err
		}
		if n != len(data) {
			return io.ErrShortWrite
		}
		offset += uint64(n)
		return nil
	})
	if err != nil {
		return err
	}
	if offset != line.Bytes {
		return search.ErrInvalid
	}
	return s.remote.Scan(ctx, 0, line.Bytes, emit)
}

// Replacement проверяет все группы template через isolated matcher до BeginEdit.
// ctx задаёт отмену, template заимствован до Close возвращённого плана. Возвращает
// план с собственным credit либо ошибку синтаксиса/группы/ресурса/worker; caller
// закрывает успешный план. Полный список имён не остаётся у root/истории.
func (s *SearchScanner) Replacement(ctx context.Context, template string) (*search.Replacement, error) {
	if s == nil || s.closed || s.remote == nil {
		return nil, search.ErrInvalid
	}
	names, release, err := s.remote.GroupNames(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return search.NewReplacement(ctx, template, names, s.admit)
}

// Close освобождает допуск matcher; повтор безопасен. Файлы вызывающий закрывает
// после завершения coordinator и подтверждения остановки I/O owner.
func (s *SearchScanner) Close() {
	if s == nil || s.closed {
		return
	}
	s.closed = true
	if s.literal != nil {
		s.literal.Close()
	}
}
