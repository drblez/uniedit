package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"math"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/highlight"
	"git.drblez.ru/drblez/uniedit/internal/lexbridge"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// lexicalIO адаптирует пять закрытых stream handles к ограниченному I/O Lexilla; processed считает прогресс чтения.
type lexicalIO struct {
	service   *platform.IOService
	gate      platform.IOGate
	handles   [5]uint64
	output    *worker.JobOutput
	processed uint64
}

// Check проверяет отмену ctx между порциями Lexilla; возвращает ctx.Err либо nil.
func (s *lexicalIO) Check(ctx context.Context) error { return ctx.Err() }

// progress насыщенно прибавляет прочитанные байты и публикует heartbeat без текста.
func (s *lexicalIO) progress(count int) error {
	if uint64(count) > math.MaxUint64-s.processed {
		s.processed = math.MaxUint64
	} else {
		s.processed += uint64(count)
	}
	return s.output.Progress(s.processed, 0, time.Now())
}

// Read читает stream с byte offset под ctx в out размером не более MaxPageBytes.
// Возвращает число скопированных байтов и ошибку I/O/прогресса либо io.EOF;
// данные не переживают вызывающий буфер, handle остаётся у service.
func (s *lexicalIO) Read(ctx context.Context, stream lexbridge.Stream, offset uint64, out []byte) (int, error) {
	if !stream.Valid() || len(out) > lexbridge.MaxPageBytes {
		return 0, platform.ErrInvalid
	}
	reply, err := s.service.Execute(ctx, s.gate, platform.ServiceRequest{Command: platform.ReadAtCommand, Handle: s.handles[stream], Offset: offset, ReadBytes: uint32(len(out))})
	if err != nil {
		return 0, err
	}
	if len(reply.Payload) > len(out) {
		return 0, platform.ErrInvalid
	}
	count := copy(out, reply.Payload)
	if err = s.progress(count); err != nil {
		return count, err
	}
	if reply.EOF {
		return count, io.EOF
	}
	return count, nil
}

// Write пишет data в выходной stream с byte offset под ctx через I/O gate.
// Возвращает фактическое число байтов либо ошибку; Source и oversized data
// отклоняются. Владение выходным файлом не передаётся.
func (s *lexicalIO) Write(ctx context.Context, stream lexbridge.Stream, offset uint64, data []byte) (int, error) {
	if !stream.Valid() || stream == lexbridge.Source || len(data) > lexbridge.MaxPageBytes {
		return 0, platform.ErrInvalid
	}
	reply, err := s.service.Execute(ctx, s.gate, platform.ServiceRequest{Command: platform.WriteAtCommand, Handle: s.handles[stream], Offset: offset, Payload: data})
	if err != nil {
		return 0, err
	}
	var result struct{ Bytes int }
	if err = json.Unmarshal(reply.Payload, &result); err != nil || result.Bytes < 0 || result.Bytes > len(data) {
		return 0, platform.ErrInvalid
	}
	return result.Bytes, nil
}

// size читает размер stream и отклоняет значения вне signed I/O диапазона.
func (s *lexicalIO) size(ctx context.Context, stream lexbridge.Stream) (uint64, error) {
	reply, err := s.service.Execute(ctx, s.gate, platform.ServiceRequest{Command: platform.SizeCommand, Handle: s.handles[stream]})
	if err != nil {
		return 0, err
	}
	var result struct{ Bytes uint64 }
	if err = json.Unmarshal(reply.Payload, &result); err != nil || result.Bytes > math.MaxInt64 {
		return 0, platform.ErrInvalid
	}
	return result.Bytes, nil
}

// digest подтверждает длину и потоковый SHA-256 stream до/после native обработки.
func (s *lexicalIO) digest(ctx context.Context, stream lexbridge.Stream, length uint64) ([32]byte, error) {
	var zero [32]byte
	size, err := s.size(ctx, stream)
	if err != nil {
		return zero, err
	}
	if size != length {
		return zero, &lexbridge.Error{Status: lexbridge.Stale}
	}
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	for offset := uint64(0); offset < length; {
		count := min(uint64(len(buffer)), length-offset)
		actual, err := s.Read(ctx, stream, offset, buffer[:count])
		if err != nil && !errors.Is(err, io.EOF) {
			return zero, err
		}
		if uint64(actual) != count {
			return zero, io.ErrUnexpectedEOF
		}
		_, _ = hash.Write(buffer[:actual])
		offset += count
	}
	copy(zero[:], hash.Sum(nil))
	return zero, nil
}

// lexBaseline проверяет capability/версии, запускает полный Lexilla pass и выдаёт manifest только после Sync/seal.
func (h *fileHandler) lexBaseline(ctx context.Context, frame worker.Frame, gate platform.IOGate, output *worker.JobOutput) (worker.Frame, error) {
	if frame.Header.Role != worker.BulkRole || frame.Header.DocumentID == 0 {
		return worker.Frame{}, platform.ErrInvalid
	}
	var args highlight.BaselineJob
	decoder := json.NewDecoder(bytes.NewReader(frame.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return worker.Frame{}, platform.ErrInvalid
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return worker.Frame{}, platform.ErrInvalid
	}
	if args.Request.Validate() != nil || args.Request.OperationID != frame.Header.OperationID || uint64(args.Request.Key.RootID) != frame.Header.RootID || uint64(args.Request.Key.Revision) != frame.Header.ExpectedRevision || args.SourceSHA256 == ([32]byte{}) {
		return worker.Frame{}, platform.ErrInvalid
	}
	native := &lexicalIO{service: h.service, gate: gate, handles: args.Streams, output: output}
	var names [5]platform.ObjectName
	seen := make(map[uint64]bool, 5)
	outputIDs := make(map[uint64]bool, 4)
	for stream, handle := range args.Streams {
		name, mode, sealed, err := h.service.StateObjectInfo(handle)
		if err != nil || seen[handle] || name.Kind != platform.CacheObject {
			return worker.Frame{}, platform.ErrInvalid
		}
		seen[handle] = true
		names[stream] = name
		if stream == 0 {
			if mode != platform.ReadOnly {
				return worker.Frame{}, platform.ErrInvalid
			}
		} else {
			if sealed || mode != platform.CreateNew || name.Generation != args.Request.GenerationID || outputIDs[name.ID] {
				return worker.Frame{}, platform.ErrInvalid
			}
			outputIDs[name.ID] = true
			size, err := native.size(ctx, lexbridge.Stream(stream))
			if err != nil {
				return worker.Frame{}, err
			}
			if size != 0 {
				return worker.Frame{}, platform.ErrInvalid
			}
		}
	}
	before, err := native.digest(ctx, lexbridge.Source, args.Request.SourceBytes)
	if err != nil {
		return worker.Frame{}, err
	}
	if before != args.SourceSHA256 {
		return worker.Frame{}, &lexbridge.Error{Status: lexbridge.Stale}
	}
	result, err := lexbridge.Run(ctx, args.Request, native)
	if err != nil {
		return worker.Frame{}, err
	}
	after, err := native.digest(ctx, lexbridge.Source, args.Request.SourceBytes)
	if err != nil {
		return worker.Frame{}, err
	}
	if after != before {
		return worker.Frame{}, &lexbridge.Error{Status: lexbridge.Stale}
	}
	refs := [3]highlight.ArtifactRef{}
	for index, stream := range []lexbridge.Stream{lexbridge.Styles, lexbridge.States, lexbridge.Folds} {
		length := result.StyleBytes
		if stream == lexbridge.States {
			length = result.StateBytes
		} else if stream == lexbridge.Folds {
			length = result.FoldBytes
		}
		digest, err := native.digest(ctx, stream, length)
		if err != nil {
			return worker.Frame{}, err
		}
		refs[index] = highlight.ArtifactRef{ID: names[stream].ID, Generation: names[stream].Generation, Bytes: length, SHA256: digest}
	}
	// Каждый Sync получает отдельный permit; частичный успех не становится Ready.
	for stream := 1; stream < len(args.Streams); stream++ {
		if _, err = h.service.Execute(ctx, gate, platform.ServiceRequest{Command: platform.SyncCommand, Handle: args.Streams[stream]}); err != nil {
			return worker.Frame{}, err
		}
	}
	if err = ctx.Err(); err != nil {
		return worker.Frame{}, err
	}
	for stream := 1; stream < len(args.Streams); stream++ {
		if err = h.service.SealCacheObject(args.Streams[stream]); err != nil {
			return worker.Frame{}, err
		}
	}
	reply := highlight.BaselineReply{Result: result, Manifest: highlight.Manifest{GenerationID: args.Request.GenerationID, Key: args.Request.Key, Length: args.Request.SourceBytes, Styles: refs[0], LineStates: refs[1], FoldLevels: refs[2], FullPass: true, Folded: true}}
	payload, err := json.Marshal(reply)
	return worker.Frame{Payload: payload}, err
}
