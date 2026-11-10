package result

import (
	"context"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// ResumeAuthorization подтверждает Wait прежних владельцев и отсутствие pins
// за boundary перед усечением. ctx ограничивает обследование; identity закрепляет
// три cache файла, boundary — уже проверенный durable префикс. Ошибка запрещает
// любое усечение и продолжение записи.
type ResumeAuthorization func(ctx context.Context, identity Identity, boundary Boundary) error

// shrinkBackend допускает усечение только собственного производного хвоста.
// Реальный RemoteFile дополнительно проверяет writable/unsealed CacheObject.
type shrinkBackend interface {
	document.PageBackend
	Shrink(context.Context, uint64) error
}

// boundedBackend предоставляет read-only представление подтверждённого префикса.
// Неподтверждённый хвост исходного файла остаётся недоступен даже при большем Size.
type boundedBackend struct {
	file  document.PageBackend
	limit uint64
}

// Size возвращает закреплённую логическую длину, учитывая отмену.
func (b boundedBackend) Size(ctx context.Context) (uint64, error) { return b.limit, ctx.Err() }

// ReadAt ограничивает чтение подтверждённым префиксом и сохраняет обычный EOF.
func (b boundedBackend) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, ErrInvalid
	}
	if uint64(offset) >= b.limit {
		return 0, io.EOF
	}
	count := min(uint64(len(data)), b.limit-uint64(offset))
	n, err := b.file.ReadAt(ctx, data[:count], offset)
	if err == nil && n < len(data) {
		err = io.EOF
	}
	return n, err
}

// WriteAt запрещает запись через read-only prefix view.
func (boundedBackend) WriteAt(context.Context, []byte, int64) (int, error) {
	return 0, document.ErrReadOnly
}

// Sync не объявляет durable чужие неподтверждённые bytes.
func (boundedBackend) Sync(context.Context) error { return document.ErrReadOnly }

// confirmedStore проверяет headers/размеры и последнюю запись подтверждённого
// index. Старые порции проверяются отдельно при чтении либо полном Resume.
func confirmedStore(ctx context.Context, files Backends, identity Identity, indexOffset, rows uint64) (*Store, error) {
	if ctx == nil || files.Metadata == nil || files.Payload == nil || files.Index == nil || !identity.valid() || indexOffset < headerBytes || indexOffset > math.MaxInt64 || (indexOffset-headerBytes)%commitBytes != 0 {
		return nil, ErrInvalid
	}
	var sizes [3]uint64
	for i, file := range []document.PageBackend{files.Metadata, files.Payload, files.Index} {
		var err error
		sizes[i], err = file.Size(ctx)
		if err != nil {
			return nil, err
		}
		if sizes[i] < headerBytes || sizes[i] > math.MaxInt64 {
			return nil, ErrCorrupt
		}
		var header [headerBytes]byte
		if err = readExact(ctx, file, header[:], 0); err != nil {
			return nil, err
		}
		if header != fileHeader(identity, byte(i+1)) {
			return nil, ErrCorrupt
		}
	}
	if indexOffset > sizes[2] {
		return nil, ErrCorrupt
	}
	s := newStore(files, identity)
	s.batches = (indexOffset - headerBytes) / commitBytes
	s.readOnly = true
	if s.batches > 0 {
		batch, err := s.readCommit(ctx, s.batches-1)
		if err != nil {
			return nil, err
		}
		if batch.first+batch.rows != rows || batch.metadataOffset > sizes[0] || batch.metadataLength > sizes[0]-batch.metadataOffset || batch.payloadEnd > sizes[1] {
			return nil, ErrCorrupt
		}
		if _, err = s.readBatch(ctx, s.batches-1, batch); err != nil {
			return nil, err
		}
		s.boundary = Boundary{Rows: rows, Matches: batch.matchesBefore + batch.matches, MetadataBytes: batch.metadataOffset + batch.metadataLength, PayloadBytes: batch.payloadEnd, IndexBytes: indexOffset}
	} else if rows != 0 {
		return nil, ErrCorrupt
	}
	s.written, s.flushed = s.boundary.PayloadBytes, s.boundary.PayloadBytes
	s.tail = sizes[0] != s.boundary.MetadataBytes || sizes[1] != s.boundary.PayloadBytes || sizes[2] != indexOffset
	return s, nil
}

// OpenAtBoundary открывает read-only представление границы, опубликованной только
// после durable search checkpoint. ctx/files/identity задают controlled I/O;
// indexOffset/rows берутся из checkpoint. Возвращает Store либо ошибку целостности.
// Проверяются headers и последняя metadata порция, остальные CRC/SHA проверяются
// по мере чтения страниц. Нет повторного полного прохода набора при каждом publish.
func OpenAtBoundary(ctx context.Context, files Backends, identity Identity, indexOffset, rows uint64) (*Store, error) {
	return confirmedStore(ctx, files, identity, indexOffset, rows)
}

// Resume проверяет весь подтверждённый metadata/index префикс до authorize и
// усечения. ctx задаёт отмену; files — три writable cache backend с Shrink;
// identity/indexOffset/rows взяты из search checkpoint. authorize обязательно
// подтверждает Wait прежних owners и pins. Возвращает writable Store или ошибку;
// отказ не разрешает слепой повтор, обследование и Resume выполняются заново.
func Resume(ctx context.Context, files Backends, identity Identity, indexOffset, rows uint64, authorize ResumeAuthorization) (*Store, error) {
	if authorize == nil {
		return nil, ErrInvalid
	}
	s, err := confirmedStore(ctx, files, identity, indexOffset, rows)
	if err != nil {
		return nil, err
	}
	boundary := s.boundary
	var trim [3]shrinkBackend
	for i, file := range []document.PageBackend{files.Metadata, files.Payload, files.Index} {
		var ok bool
		trim[i], ok = file.(shrinkBackend)
		if !ok {
			return nil, ErrInvalid
		}
	}
	checked, err := Open(ctx, Backends{Metadata: boundedBackend{files.Metadata, boundary.MetadataBytes}, Payload: boundedBackend{files.Payload, boundary.PayloadBytes}, Index: boundedBackend{files.Index, boundary.IndexBytes}}, identity)
	if err != nil {
		return nil, err
	}
	if checked.boundary != boundary || checked.tail {
		return nil, ErrCorrupt
	}
	if err = authorize(ctx, identity, boundary); err != nil {
		return nil, err
	}
	// Сначала index: после crash ни один оставшийся Commit не ссылается на уже
	// удалённый payload. Собственный старый checkpoint остаётся валиден на каждом шаге.
	for _, item := range []struct {
		file shrinkBackend
		size uint64
	}{{trim[2], boundary.IndexBytes}, {trim[0], boundary.MetadataBytes}, {trim[1], boundary.PayloadBytes}} {
		if err = item.file.Shrink(ctx, item.size); err != nil {
			return nil, err
		}
		if err = item.file.Sync(ctx); err != nil {
			return nil, err
		}
	}
	checked.files, checked.readOnly, checked.tail = files, false, false
	return checked, nil
}
