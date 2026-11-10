package view

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"math"
)

// VisibilityDraftBoundary закрепляет только полные записанные страницы draft.
// Partial working bitmap остаётся в отдельном checkpoint job, не объявляется EOF.
type VisibilityDraftBoundary struct {
	// Identity относится к одному source/root и поколению derived writer.
	Identity VisibilityIdentity
	// ExpectedTotal различает unknown и доказанный total=0.
	ExpectedTotal document.Count
	// Lines/Visible/Pages — подтверждённые строки/ones/страницы файлов.
	Lines, Visible, Pages uint64
	// DataEnd/DirectoryEnd — точные Sync boundaries; хвост не отбрасывается молча.
	DataEnd, DirectoryEnd uint64
	// Partial означает записанную последнюю неполную страницу.
	Partial bool
}

// SyncDraft синхронизирует полные страницы w в порядке data→directory, без Ready.
// ctx задаёт срок; возвращает boundary/ошибку. Отказ закрывает writer для записи.
func (w *VisibilityWriter) SyncDraft(ctx context.Context) (boundary VisibilityDraftBoundary, failure error) {
	if w == nil || w.failed || w.finished {
		return boundary, ErrVisibilityCorrupt
	}
	defer func() {
		if failure != nil {
			w.failed = true
		}
	}()
	if err := w.data.Sync(ctx); err != nil {
		return boundary, err
	}
	if err := w.directory.Sync(ctx); err != nil {
		return boundary, err
	}
	total := document.Count{}
	if !w.dynamic {
		total = document.Count{Known: true, Value: w.header.lines}
	}
	return VisibilityDraftBoundary{Identity: w.header.identity, ExpectedTotal: total, Lines: w.lines, Visible: w.visible, Pages: w.written, DataEnd: w.header.dataEnd, DirectoryEnd: w.header.directoryEnd, Partial: w.partial}, nil
}

// ResumeVisibilityDraft восстанавливает writer на exact boundary после физической
// остановки/Wait прежнего owner. ctx управляет I/O; files должны быть переоткрыты
// caller-ом. Возвращает writer/ошибку; неподтверждённый хвост требует отдельной
// инспекции/нового поколения, здесь нет автоматического shrink или overwrite.
func ResumeVisibilityDraft(ctx context.Context, boundary VisibilityDraftBoundary, data, directory document.PageBackend) (*VisibilityWriter, error) {
	if ctx == nil || data == nil || directory == nil || boundary.validate() != nil {
		return nil, ErrVisibilityCorrupt
	}
	for i, file := range []document.PageBackend{data, directory} {
		size, err := file.Size(ctx)
		if err != nil {
			return nil, err
		}
		expected := boundary.DataEnd
		if i == 1 {
			expected = boundary.DirectoryEnd
		}
		if size != expected {
			return nil, ErrVisibilityCorrupt
		}
		raw := make([]byte, VisibilityHeaderBytes)
		if err = visibilityRead(ctx, file, raw, 0); err != nil {
			return nil, err
		}
		if raw[7] != 0 {
			return nil, ErrVisibilityCorrupt
		}
		// Draft header остаётся исходным placeholder: Sync boundary находится
		// только в проверенном checkpoint, а не выводится из размера хвоста.
		header := visibilityHeader{identity: boundary.Identity, lines: boundary.ExpectedTotal.Value, pages: visibilityPages(boundary.ExpectedTotal.Value), dataEnd: VisibilityHeaderBytes, directoryEnd: VisibilityHeaderBytes}
		expectedHeader := encodeVisibilityHeader(header, byte(i+1))
		if string(raw) != string(expectedHeader) {
			return nil, ErrVisibilityCorrupt
		}
	}
	header := visibilityHeader{identity: boundary.Identity, lines: boundary.ExpectedTotal.Value, pages: visibilityPages(boundary.ExpectedTotal.Value), visible: 0, dataEnd: boundary.DataEnd, directoryEnd: boundary.DirectoryEnd}
	// Проверяем последний сохранённый record с фактическими totals, не Ready marker.
	reader := &VisibilityStore{header: visibilityHeader{identity: boundary.Identity, lines: boundary.Lines, pages: boundary.Pages, visible: boundary.Visible, dataEnd: boundary.DataEnd, directoryEnd: boundary.DirectoryEnd}, data: data, directory: directory}
	if boundary.Pages > 0 {
		if _, _, _, err := reader.readEntry(ctx, boundary.Pages-1); err != nil {
			return nil, err
		}
	}
	return &VisibilityWriter{header: header, data: data, directory: directory, written: boundary.Pages, lines: boundary.Lines, visible: boundary.Visible, dynamic: !boundary.ExpectedTotal.Known, partial: boundary.Partial}, nil
}

// validate проверяет durable координаты без обращения к backend до restore.
func (b VisibilityDraftBoundary) validate() error {
	if !visibilityIdentityValid(b.Identity) || b.ExpectedTotal.Validate() != nil || b.Visible > b.Lines || b.Pages != visibilityPages(b.Lines) || b.DataEnd < VisibilityHeaderBytes || b.DataEnd > math.MaxInt64 || b.Pages > (math.MaxInt64-VisibilityHeaderBytes)/visibilityEntryBytes || b.DirectoryEnd != VisibilityHeaderBytes+b.Pages*visibilityEntryBytes || b.Partial != (b.Lines%VisibilityPageLines != 0) || b.ExpectedTotal.Known && b.Lines > b.ExpectedTotal.Value {
		return ErrVisibilityCorrupt
	}
	return nil
}
