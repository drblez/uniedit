package search

import (
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// pathQueueHeaderBytes и pathQueueFrameBytes ограничивают только рабочий кадр,
// число каталогов/элементов остаётся дисковым uint64 потоком.
const pathQueueHeaderBytes = 64

// pathQueueFrameBytes ограничивает одну дисковую запись очереди путей 256 КиБ.
const pathQueueFrameBytes = 256 << 10

// pathQueueCRC защищает каждый durable кандидат пути от частичной записи.
var pathQueueCRC = crc32.MakeTable(crc32.Castagnoli)

// PathQueueBoundary позволяет scope checkpoint закрепить текущий FIFO cursor.
type PathQueueBoundary struct {
	// Head — следующий record, Tail — конец полного записанного префикса.
	Head, Tail uint64
}

// PathQueue хранит BFS очередь каталогов на диске, не стек fd/массив всех путей.
// Один owner вызывает методы последовательно; backend принадлежит controlled worker.
type PathQueue struct {
	// backend/identity закреплены для одного запроса; cursor относится к полным frames.
	backend  document.PageBackend
	identity [32]byte
	cursor   PathQueueBoundary
	// failed запрещает слепой повтор после неопределённой записи.
	failed bool
}

// pathQueueHeader кодирует query identity до первой постановки пути в очередь.
func pathQueueHeader(identity [32]byte) [pathQueueHeaderBytes]byte {
	var data [pathQueueHeaderBytes]byte
	copy(data[:4], "USQ1")
	binary.LittleEndian.PutUint16(data[4:6], 1)
	copy(data[8:40], identity[:])
	binary.LittleEndian.PutUint32(data[60:], crc32.Checksum(data[:60], pathQueueCRC))
	return data
}

// CreatePathQueue создаёт schema 1 в пустом backend для ненулевой identity.
// ctx ограничивает I/O; возвращает queue либо ошибку, не удаляя частичные данные.
// Sync имени созданного CacheObject остаётся обязанностью caller.
func CreatePathQueue(ctx context.Context, backend document.PageBackend, identity [32]byte) (*PathQueue, error) {
	if ctx == nil || backend == nil || identity == [32]byte{} {
		return nil, ErrInvalid
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return nil, err
	}
	if size != 0 {
		return nil, ErrInvalid
	}
	header := pathQueueHeader(identity)
	n, err := backend.WriteAt(ctx, header[:], 0)
	if err != nil {
		return nil, err
	}
	if n != len(header) {
		return nil, io.ErrShortWrite
	}
	if err = backend.Sync(ctx); err != nil {
		return nil, err
	}
	return &PathQueue{backend: backend, identity: identity, cursor: PathQueueBoundary{Head: pathQueueHeaderBytes, Tail: pathQueueHeaderBytes}}, nil
}

// OpenPathQueue проверяет сохранённую границу и принадлежность backend запросу.
// ctx задаёт отмену; cursor получен только после Sync и подтверждения старого owner.
// Возвращает queue либо ошибку; лишний физический хвост автоматически не удаляется.
func OpenPathQueue(ctx context.Context, backend document.PageBackend, identity [32]byte, cursor PathQueueBoundary) (*PathQueue, error) {
	if ctx == nil || backend == nil || identity == [32]byte{} || cursor.Head < pathQueueHeaderBytes || cursor.Head > cursor.Tail || cursor.Tail > math.MaxInt64 {
		return nil, ErrInvalid
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return nil, err
	}
	if cursor.Tail > size {
		return nil, ErrCheckpointCorrupt
	}
	var header [pathQueueHeaderBytes]byte
	n, err := backend.ReadAt(ctx, header[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if n != len(header) || header != pathQueueHeader(identity) {
		return nil, ErrCheckpointCorrupt
	}
	return &PathQueue{backend: backend, identity: identity, cursor: cursor}, nil
}

// Boundary возвращает cursor без I/O; caller вызывает Sync перед сохранением его manifest.
func (q *PathQueue) Boundary() PathQueueBoundary { return q.cursor }

// Push ставит абсолютный UTF-8 path в FIFO. ctx ограничивает файловый шаг.
// Возвращает ошибку границ/кодировки/Write; при short write Tail не продвигается.
// Ограничен один frame, не число каталогов или глубина дерева.
func (q *PathQueue) Push(ctx context.Context, path string) error {
	if q == nil || ctx == nil || q.failed || !filepath.IsAbs(path) || !utf8.ValidString(path) || strings.ContainsRune(path, 0) || len(path) == 0 || len(path)+8 > pathQueueFrameBytes || uint64(len(path)+8) > math.MaxInt64-q.cursor.Tail {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	frame := make([]byte, 8, len(path)+8)
	binary.LittleEndian.PutUint32(frame[:4], uint32(len(path)))
	binary.LittleEndian.PutUint32(frame[4:8], crc32.Checksum([]byte(path), pathQueueCRC))
	frame = append(frame, path...)
	n, err := q.backend.WriteAt(ctx, frame, int64(q.cursor.Tail))
	if err != nil || n != len(frame) {
		q.failed = true
		if err == nil {
			err = io.ErrShortWrite
		}
		return err
	}
	q.cursor.Tail += uint64(n)
	return nil
}

// Pop возвращает следующий полный path и ok=false только при Head==Tail.
// ctx управляет I/O; повреждённый/неполный frame не пропускается и не считается EOF.
// Чтение одного пути использует ≤256 КиБ, число каталогов не материализуется.
func (q *PathQueue) Pop(ctx context.Context) (string, bool, error) {
	if q == nil || ctx == nil || q.failed {
		return "", false, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if q.cursor.Head == q.cursor.Tail {
		return "", false, nil
	}
	if q.cursor.Tail-q.cursor.Head < 8 {
		return "", false, ErrCheckpointCorrupt
	}
	var header [8]byte
	n, err := q.backend.ReadAt(ctx, header[:], int64(q.cursor.Head))
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false, err
	}
	if n != len(header) {
		return "", false, ErrCheckpointCorrupt
	}
	length := uint64(binary.LittleEndian.Uint32(header[:4]))
	if length == 0 || length+8 > pathQueueFrameBytes || length > q.cursor.Tail-q.cursor.Head-8 {
		return "", false, ErrCheckpointCorrupt
	}
	data := make([]byte, int(length))
	n, err = q.backend.ReadAt(ctx, data, int64(q.cursor.Head+8))
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false, err
	}
	if uint64(n) != length || crc32.Checksum(data, pathQueueCRC) != binary.LittleEndian.Uint32(header[4:8]) || !utf8.Valid(data) || !filepath.IsAbs(string(data)) || strings.IndexByte(string(data), 0) >= 0 {
		return "", false, ErrCheckpointCorrupt
	}
	q.cursor.Head += length + 8
	return string(data), true, nil
}

// Sync закрепляет полный Tail до сохранения scope cursor; ctx задаёт I/O deadline.
// Возвращает ошибку durability и запрещает слепой повтор записи после отказа.
func (q *PathQueue) Sync(ctx context.Context) error {
	if q == nil || ctx == nil || q.failed {
		return ErrInvalid
	}
	if err := q.backend.Sync(ctx); err != nil {
		q.failed = true
		return err
	}
	return nil
}
