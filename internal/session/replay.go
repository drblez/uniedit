package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"hash/crc32"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// WALSink готовит только отдельный disk draft. Commit публикует целую транзакцию
// после проверки count/hash; Abort отпускает draft metadata, не удаляя файлы до
// Wait их владельцев. Неоднозначная ошибка самого Commit требует обследования.
type WALSink interface {
	Begin(context.Context, WALRecord) error
	Store(context.Context, WALStore) error
	Commit(context.Context, WALRecord) error
	Abort(context.Context) error
}

// ReplayResult хранит Base, последний проверенный Last, CommittedBytes
// и Commits полного префикса. CommitUncertain означает неизвестный исход
// публикации sink, требующий обследования без слепого повтора.
type ReplayResult struct {
	Base                    WALBase
	Last                    WALRecord
	CommittedBytes, Commits uint64
	CommitUncertain         bool
}

// readWALExact читает всю запрошенную порцию; короткое чтение возвращает ErrWALTruncated.
func readWALExact(ctx context.Context, backend document.PageBackend, data []byte, offset uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := backend.ReadAt(ctx, data, int64(offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n != len(data) {
		return ErrWALTruncated
	}
	return nil
}

// ReplayWAL допускается только после подтверждённого Wait прежнего writer.
// Никаких Write/truncate: повреждение останавливает разбор на первом дефекте,
// оставляя вызывающему подтверждённый префикс и отдельную причину отказа.
func ReplayWAL(ctx context.Context, backend document.PageBackend, sink WALSink) (result ReplayResult, failure error) {
	if ctx == nil || backend == nil || sink == nil {
		return result, document.ErrInvalid
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return result, err
	}
	if size > math.MaxInt64 {
		return result, document.ErrOverflow
	}
	if size < walHeaderBytes {
		return result, ErrWALTruncated
	}
	var header [walHeaderBytes]byte
	if err = readWALExact(ctx, backend, header[:], 0); err != nil {
		return result, err
	}
	base, err := decodeWALHeader(header[:])
	if err != nil {
		return result, err
	}
	if receiver, ok := sink.(interface {
		BeginBase(context.Context, WALBase) error
	}); ok {
		if err = receiver.BeginBase(ctx, base); err != nil {
			return result, err
		}
	}
	result.Base = base
	result.Last = WALRecord{Sequence: base.Sequence, Revision: base.Revision, BeforeRoot: base.Root, AfterRoot: base.Root, History: base.History}
	result.CommittedBytes = walHeaderBytes
	pending := false
	defer func() {
		if pending {
			failure = errors.Join(failure, sink.Abort(ctx))
		}
	}()
	var record WALRecord
	var digest hash.Hash
	stores := uint64(0)
	for offset := uint64(walHeaderBytes); offset < size; {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		if size-offset < walFrameHeaderBytes {
			return result, ErrWALTruncated
		}
		var frameHeader [walFrameHeaderBytes]byte
		if err = readWALExact(ctx, backend, frameHeader[:], offset); err != nil {
			return result, err
		}
		if string(frameHeader[:4]) != "UEWF" {
			return result, ErrWALCorrupt
		}
		if binary.LittleEndian.Uint16(frameHeader[4:6]) != 1 || binary.LittleEndian.Uint16(frameHeader[6:8]) != 0 {
			return result, ErrWALSchema
		}
		if !allZero(frameHeader[9:12]) || !allZero(frameHeader[28:]) {
			return result, ErrWALCorrupt
		}
		kind := frameHeader[8]
		bodyBytes := uint64(binary.LittleEndian.Uint32(frameHeader[12:16]))
		sequence := binary.LittleEndian.Uint64(frameHeader[16:24])
		if bodyBytes > WALMaxFrameBytes-walFrameHeaderBytes {
			return result, ErrWALCorrupt
		}
		// Schema 1 имеет только эти фиксированные DTO: до аллокации проверяются
		// и общий предел кадра, и точная длина конкретного вида.
		if !(kind == walBegin && bodyBytes == 144 || kind == walStore && bodyBytes == 64 || kind == walCommit && bodyBytes == 40) {
			return result, ErrWALCorrupt
		}
		if bodyBytes > size-offset-walFrameHeaderBytes {
			return result, ErrWALTruncated
		}
		body := make([]byte, bodyBytes)
		if err = readWALExact(ctx, backend, body, offset+walFrameHeaderBytes); err != nil {
			return result, err
		}
		crc := crc32.Update(0, walCRC, frameHeader[:24])
		crc = crc32.Update(crc, walCRC, frameHeader[28:])
		crc = crc32.Update(crc, walCRC, body)
		if crc != binary.LittleEndian.Uint32(frameHeader[24:28]) {
			return result, ErrWALCorrupt
		}
		end := offset + walFrameHeaderBytes + bodyBytes
		switch kind {
		case walBegin:
			if pending || result.Last.Sequence == math.MaxUint64 || sequence != result.Last.Sequence+1 {
				return result, ErrWALCorrupt
			}
			record, err = decodeWALRecord(body, sequence)
			if err != nil {
				return result, err
			}
			if record.BeforeRoot != result.Last.AfterRoot || record.Revision <= result.Last.Revision {
				return result, ErrWALCorrupt
			}
			if err = sink.Begin(ctx, record); err != nil {
				return result, err
			}
			pending = true
			digest = sha256.New()
			stores = 0
			_, _ = digest.Write(frameHeader[:])
			_, _ = digest.Write(body)
		case walStore:
			if !pending || sequence != record.Sequence || stores == math.MaxUint64 {
				return result, ErrWALCorrupt
			}
			store, err := decodeWALStore(body)
			if err != nil {
				return result, err
			}
			if err = sink.Store(ctx, store); err != nil {
				return result, err
			}
			stores++
			_, _ = digest.Write(frameHeader[:])
			_, _ = digest.Write(body)
		case walCommit:
			if !pending || sequence != record.Sequence || binary.LittleEndian.Uint64(body[:8]) != stores || !bytes.Equal(body[8:], digest.Sum(nil)) {
				return result, ErrWALCorrupt
			}
			// При ошибке Commit нельзя автоматически удалить спорные участники.
			pending = false
			if err = sink.Commit(ctx, record); err != nil {
				result.CommitUncertain = true
				return result, err
			}
			result.Last = record
			result.CommittedBytes = end
			result.Commits++
		}
		offset = end
	}
	if pending {
		return result, ErrWALTruncated
	}
	return result, nil
}
