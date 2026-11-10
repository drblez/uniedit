package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"math"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// Field заимствует chunks для временной обработки. Commit вызывается только
// после проверки всей записи, включая footer SHA; Reject отменяет её staging.
type SaveJournalSink interface {
	Begin(context.Context, uint64, uint64) error
	Field(context.Context, uint32, uint64, []byte, bool) error
	Commit(context.Context, SaveBinding, platform.SaveEvidence) error
	Reject(context.Context, uint64, error) error
}

// SaveJournalResult описывает OperationID, Records/Bytes проверенного
// префикса, Binding и Last evidence, Seal последней записи, Complete полного
// разбора и PathSHA пяти неизменных путей. Partial result не означает Save success.
type SaveJournalResult struct {
	OperationID, Records, Bytes uint64
	Binding                     SaveBinding
	Last                        platform.SaveEvidence
	Seal                        [32]byte
	Complete                    bool
	PathSHA                     [5][32]byte
}

// saveRecordSink собирает только фиксированную metadata и проверяет пути потоково перед visitor Commit.
type saveRecordSink struct {
	operation, sequence uint64
	previous            platform.SaveEvidence
	visitor             SaveJournalSink
	fixed               [2][saveMetadataBytes]byte
	used                [2]uint64
	seen                uint8
	paths               [5]uint64
	digests             [5]hash.Hash
	pathSHA             [5][32]byte
	carry               [utf8.UTFMax]byte
	carryBytes          int
	binding             SaveBinding
	evidence            platform.SaveEvidence
	cause               error
	expectedBinding     *SaveBinding
	expectedPaths       *[5][32]byte
	begun, rejected     bool
}

// newSaveRecordSink связывает ожидаемые operation/sequence/previous evidence с необязательным visitor.
func newSaveRecordSink(operation, sequence uint64, last platform.SaveEvidence, visitor SaveJournalSink) *saveRecordSink {
	return &saveRecordSink{operation: operation, sequence: sequence, previous: last, visitor: visitor}
}

// BeginDocument сверяет id с operation под ctx и вызывает visitor.Begin.
// Возвращает ошибку схемы или visitor; до Commit всё остаётся draft.
func (s *saveRecordSink) BeginDocument(ctx context.Context, id uint64) error {
	if id != s.operation {
		return ErrSaveJournalCorrupt
	}
	if s.visitor != nil {
		s.begun = true
		s.cause = s.visitor.Begin(ctx, s.operation, s.sequence)
		return s.cause
	}
	return nil
}

// path проверяет UTF-8/NUL потока пути с ограниченным carry между chunks.
func (s *saveRecordSink) path(data []byte, last bool) error {
	for _, value := range data {
		if value == 0 || s.carryBytes == len(s.carry) {
			return source.ErrInvalidPath
		}
		s.carry[s.carryBytes] = value
		s.carryBytes++
		if utf8.FullRune(s.carry[:s.carryBytes]) {
			r, n := utf8.DecodeRune(s.carry[:s.carryBytes])
			if r == utf8.RuneError && n == 1 || n != s.carryBytes {
				return source.ErrInvalidPath
			}
			s.carryBytes = 0
		}
	}
	if last && s.carryBytes != 0 {
		return source.ErrInvalidPath
	}
	return nil
}

// Field принимает tag/offset/data/last под ctx, ограничивает metadata
// и считает hash путей. Возвращает ошибку порядка/пути/visitor без публикации.
func (s *saveRecordSink) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	if tag <= 2 {
		if tag == 0 || offset != s.used[tag-1] || offset > saveMetadataBytes || uint64(len(data)) > saveMetadataBytes-offset {
			return ErrSaveJournalCorrupt
		}
		copy(s.fixed[tag-1][offset:], data)
		s.used[tag-1] += uint64(len(data))
	} else if tag <= 7 {
		index := tag - 3
		if offset == 0 {
			s.carryBytes = 0
			s.digests[index] = sha256.New()
		}
		if s.digests[index] == nil || offset != s.paths[index] {
			return ErrSaveJournalCorrupt
		}
		if err := s.path(data, last); err != nil {
			return err
		}
		s.paths[index] += uint64(len(data))
		_, _ = s.digests[index].Write(data)
		if last {
			copy(s.pathSHA[index][:], s.digests[index].Sum(nil))
		}
	}
	if tag <= 7 && last {
		s.seen |= 1 << (tag - 1)
	}
	if s.visitor != nil {
		if err := s.visitor.Field(ctx, tag, offset, data, last); err != nil {
			s.cause = err
			return err
		}
	}
	return nil
}

// decodeSaveMetadata строго разбирает ровно один JSON объект без неизвестных полей.
func decodeSaveMetadata(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return ErrSaveJournalCorrupt
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return ErrSaveJournalCorrupt
	}
	return nil
}

// ValidateDocument проверяет id, полноту metadata/путей, binding и переход
// этапов под ctx. Возвращает ошибку формата/версии; visitor ещё не Commit.
func (s *saveRecordSink) ValidateDocument(ctx context.Context, id uint64) error {
	if id != s.operation || s.seen != 127 || s.paths[0] == 0 || s.paths[1] == 0 || s.paths[2] == 0 {
		return ErrSaveJournalCorrupt
	}
	if err := decodeSaveMetadata(s.fixed[0][:s.used[0]], &s.binding); err != nil {
		return err
	}
	if err := decodeSaveMetadata(s.fixed[1][:s.used[1]], &s.evidence); err != nil {
		return err
	}
	if s.binding.Validate() != nil || s.evidence.OperationID != s.operation || !validSaveCore(s.evidence, s.binding) || !validSaveTransition(s.previous, s.evidence) {
		return ErrSaveJournalCorrupt
	}
	if s.evidence.TempIdentity.System == "Windows" && (s.paths[3] == 0 || s.paths[4] == 0) {
		return ErrSaveJournalCorrupt
	}
	if s.expectedBinding != nil && s.binding != *s.expectedBinding {
		return ErrSaveJournalCorrupt
	}
	if s.expectedPaths != nil && s.pathSHA != *s.expectedPaths {
		return ErrSaveJournalCorrupt
	}
	return ctx.Err()
}

// CommitDocument передаёт проверенные binding/evidence visitor под ctx.
// id ранее проверен; возвращает ошибку visitor без автоматического повтора.
func (s *saveRecordSink) CommitDocument(ctx context.Context, id uint64) error {
	return ctx.Err()
}

// RejectDocument передаёт id/cause visitor.Reject под ctx не более одного
// раза. Возвращает объединённую причину staging/visitor, не публикует запись.
func (s *saveRecordSink) RejectDocument(ctx context.Context, id uint64, cause error) error {
	if s.cause == nil {
		s.cause = cause
	}
	if s.visitor != nil && s.begun && !s.rejected {
		s.rejected = true
		return s.visitor.Reject(ctx, id, cause)
	}
	return nil
}

// ReadSaveJournal читает только проверенный префикс. Paths передаются bounded
// chunks потребителю, не собираются в список/RawMessage. Last содержит только
// фиксированную metadata. Чтение само не устанавливает фактический исход Save:
// перед обследованием/cleanup caller подтверждает Wait I/O owner и проверяет
// original/candidate/оба backup; записи пользовательского файла здесь нет.
func ReadSaveJournal(ctx context.Context, backend document.PageBackend, visitor SaveJournalSink) (result SaveJournalResult, failure error) {
	if ctx == nil || backend == nil {
		return result, document.ErrInvalid
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return result, err
	}
	if size > math.MaxInt64 {
		return result, ErrSaveJournalCorrupt
	}
	for result.Bytes < size {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		if size-result.Bytes < saveEnvelopeBytes {
			return result, ErrSaveJournalTruncated
		}
		var header [saveEnvelopeBytes]byte
		if err = readWALExact(ctx, backend, header[:], result.Bytes); err != nil {
			return result, err
		}
		if string(header[:4]) != "UESR" {
			return result, ErrSaveJournalCorrupt
		}
		if binary.LittleEndian.Uint16(header[4:6]) != 1 {
			return result, ErrSaveJournalSchema
		}
		sum := sha256.Sum256(header[:64])
		if !equalHash(sum, header[64:]) {
			return result, ErrSaveJournalCorrupt
		}
		operation := binary.LittleEndian.Uint64(header[8:16])
		sequence := binary.LittleEndian.Uint64(header[16:24])
		length := binary.LittleEndian.Uint64(header[24:32])
		if operation == 0 || sequence != result.Records+1 || result.Records != 0 && operation != result.OperationID || !equalHash(result.Seal, header[32:64]) || length < manifestHeaderBytes+3*manifestPageBytes {
			return result, ErrSaveJournalCorrupt
		}
		base := result.Bytes + saveEnvelopeBytes
		if length > size-base {
			return result, ErrSaveJournalTruncated
		}
		section := saveSection{backend: backend, base: base, limit: length}
		bodyHeader, err := ReadManifestHeader(ctx, section)
		if err != nil {
			return result, err
		}
		if bodyHeader.Generation != sequence || bodyHeader.Extra != ([48]byte{'S', 'A', 'V', 'E', 1}) {
			return result, ErrSaveJournalCorrupt
		}
		check := newSaveRecordSink(operation, sequence, result.Last, visitor)
		if result.Records != 0 {
			check.expectedBinding = &result.Binding
			check.expectedPaths = &result.PathSHA
		}
		record, err := ReadManifest(ctx, section, check)
		if err != nil {
			return result, errors.Join(err, check.cause, check.RejectDocument(ctx, operation, err))
		}
		if !record.Complete || record.Committed != 1 || record.Rejected != 0 || record.Uncertain != 0 || record.Header.Generation != sequence || record.Header.Extra != ([48]byte{'S', 'A', 'V', 'E', 1}) {
			return result, errors.Join(ErrSaveJournalCorrupt, check.cause, check.RejectDocument(ctx, operation, ErrSaveJournalCorrupt))
		}
		if result.Records != 0 && check.binding != result.Binding {
			return result, ErrSaveJournalCorrupt
		}
		if visitor != nil {
			if err = visitor.Commit(ctx, check.binding, check.evidence); err != nil {
				return result, errors.Join(err, check.RejectDocument(ctx, operation, err))
			}
		}
		result.OperationID = operation
		result.Records = sequence
		result.Bytes = base + length
		result.Binding = check.binding
		result.Last = check.evidence
		result.Seal = record.Seal.SHA256
		result.PathSHA = check.pathSHA
	}
	if result.Records == 0 {
		return result, ErrSaveJournalTruncated
	}
	result.Complete = true
	return result, nil
}
