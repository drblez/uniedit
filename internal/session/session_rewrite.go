package session

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// SessionEdit меняет фиксированную metadata до записи Commit. Путь источника
// остаётся прежним: для его изменения caller создаёт новый элемент явно.
type SessionEdit func(context.Context, SessionDocument, BufferPreferences) (SessionDocument, BufferPreferences, error)
type RewriteResult struct {
	Source ManifestResult
	Seal   ManifestSeal
}

type sessionCopy struct {
	writer     *ManifestWriter
	spool      document.PageBackend
	edit       SessionEdit
	start, end uint64
	failure    error
	digest     hash.Hash
}

func (s *sessionCopy) BeginDocument(ctx context.Context, id uint64) error {
	if s.failure != nil {
		return s.failure
	}
	s.start = s.end
	s.digest = sha256.New()
	return ctx.Err()
}
func (s *sessionCopy) write(ctx context.Context, data []byte) error {
	if s.failure != nil {
		return s.failure
	}
	if uint64(len(data)) > math.MaxInt64-s.end {
		s.failure = document.ErrOverflow
		return s.failure
	}
	if err := ctx.Err(); err != nil {
		s.failure = err
		return err
	}
	n, err := s.spool.WriteAt(ctx, data, int64(s.end))
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		s.failure = err
		return err
	}
	_, _ = s.digest.Write(data)
	s.end += uint64(n)
	return nil
}
func (s *sessionCopy) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	var header [24]byte
	binary.LittleEndian.PutUint32(header[:4], tag)
	if last {
		header[4] = 1
	}
	binary.LittleEndian.PutUint64(header[8:16], offset)
	binary.LittleEndian.PutUint64(header[16:24], uint64(len(data)))
	if err := s.write(ctx, header[:]); err != nil {
		return err
	}
	return s.write(ctx, data)
}
func (s *sessionCopy) copyDocument(ctx context.Context, state SessionDocument, prefs BufferPreferences) error {
	original := state
	if s.edit != nil {
		var err error
		state, prefs, err = s.edit(ctx, state, prefs)
		if err != nil {
			return err
		}
	}
	if state.Document.ID != original.Document.ID || state.Document.SourceID != original.Document.SourceID || state.Source != original.Source {
		return document.ErrInvalid
	}
	fixed, err := EncodeSessionDocument(state)
	if err != nil {
		return err
	}
	preferences, err := EncodeBufferPreferences(prefs)
	if err != nil {
		return err
	}
	if err = s.writer.BeginDocument(ctx, uint64(state.Document.ID)); err != nil {
		return err
	}
	var payload [manifestPayloadBytes]byte
	verify := sha256.New()
	for offset := s.start; offset < s.end; {
		var header [24]byte
		if err = readWALExact(ctx, s.spool, header[:], offset); err != nil {
			return err
		}
		_, _ = verify.Write(header[:])
		offset += 24
		tag := binary.LittleEndian.Uint32(header[:4])
		position := binary.LittleEndian.Uint64(header[8:16])
		length := binary.LittleEndian.Uint64(header[16:24])
		if length > uint64(len(payload)) || length > s.end-offset {
			return ErrManifestCorrupt
		}
		if err = readWALExact(ctx, s.spool, payload[:length], offset); err != nil {
			return err
		}
		_, _ = verify.Write(payload[:length])
		offset += length
		switch tag {
		case SessionStateField:
			if position == 0 {
				err = s.writer.WriteFieldBytes(ctx, tag, fixed[:])
			}
		case SessionPreferencesField:
			if position == 0 {
				err = s.writer.WriteFieldBytes(ctx, tag, preferences[:])
			}
		default:
			err = s.writer.WriteFieldChunk(ctx, tag, position, payload[:length], header[4] == 1)
		}
		if err != nil {
			return err
		}
	}
	if !equalHashBytes(verify.Sum(nil), s.digest.Sum(nil)) {
		return ErrManifestCorrupt
	}
	return s.writer.CommitDocument(ctx)
}
func (s *sessionCopy) CommitDocument(ctx context.Context, state SessionDocument, prefs BufferPreferences) error {
	if s.failure != nil {
		return s.failure
	}
	s.failure = s.copyDocument(ctx, state, prefs)
	return s.failure
}
func (s *sessionCopy) RejectDocument(ctx context.Context, id uint64, cause error) error {
	return s.failure
}

// RewriteSession создаёт новый draft: source не изменяется ни при каком исходе.
// Compatible minor/Extra и каждый unknown field сохраняются побайтно. Spool и
// destination — отдельные пустые owned files, не source и не друг друга.
// Память O(1), диск O(input+output), один проход и один открытый spool. Неуспешный
// исход/Rejected требует обследования; наличие Seal само по себе не публикует draft.
func RewriteSession(ctx context.Context, source, destination, spool document.PageBackend, generation uint64, validate SessionValidator, edit SessionEdit) (result RewriteResult, failure error) {
	if ctx == nil || source == nil || destination == nil || spool == nil {
		return result, document.ErrInvalid
	}
	header, err := ReadManifestHeader(ctx, source)
	if err != nil {
		return result, err
	}
	if generation <= header.Generation {
		return result, document.ErrStale
	}
	for _, backend := range []document.PageBackend{destination, spool} {
		size, err := backend.Size(ctx)
		if err != nil {
			return result, err
		}
		if size != 0 {
			return result, document.ErrInvalid
		}
	}
	header.Generation = generation
	writer, err := CreateManifest(ctx, destination, header)
	if err != nil {
		return result, err
	}
	sink := &sessionCopy{writer: writer, spool: spool, edit: edit}
	result.Source, err = ReadSession(ctx, source, sink, validate)
	if sink.failure != nil {
		return result, errors.Join(err, sink.failure)
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	// Проверенные элементы уже перенесены; footer делает отдельный draft читаемым
	// даже при повреждении исходного элемента. Caller видит исходную ошибку/rejected.
	result.Seal, failure = writer.Finish(ctx)
	if failure == nil {
		checked, err := ReadSession(ctx, destination, sessionDiscard{}, nil)
		if err != nil {
			failure = err
		} else if !checked.Complete || checked.Header != header || checked.Committed != result.Seal.Documents || checked.Rejected != 0 || checked.Uncertain != 0 {
			failure = ErrManifestCorrupt
		}
		if failure == nil && checked.Seal != result.Seal {
			failure = ErrManifestCorrupt
		}
		if failure != nil {
			result.Seal = ManifestSeal{}
		}
	}
	if result.Source.Rejected != 0 || result.Source.Uncertain != 0 {
		err = errors.Join(err, ErrManifestCorrupt)
	}
	return result, errors.Join(err, failure)
}

// Повторное чтение draft не создаёт модель документов и не удерживает fields.
type sessionDiscard struct{}

func (sessionDiscard) BeginDocument(ctx context.Context, id uint64) error { return ctx.Err() }
func (sessionDiscard) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	return ctx.Err()
}
func (sessionDiscard) CommitDocument(ctx context.Context, state SessionDocument, prefs BufferPreferences) error {
	return ctx.Err()
}
func (sessionDiscard) RejectDocument(ctx context.Context, id uint64, cause error) error { return cause }
