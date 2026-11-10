package session

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"io"
	"math"
	"sort"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// SessionEdit меняет фиксированную metadata до записи Commit. Путь источника
// остаётся прежним: для его изменения caller создаёт новый элемент явно.
type SessionEdit func(context.Context, SessionDocument, BufferPreferences) (SessionDocument, BufferPreferences, error)

// RewriteResult сохраняет исходы проверки Source и Seal нового отдельного
// manifest; при ошибке наличие Seal не разрешает автоматическую активацию.
type RewriteResult struct {
	Source ManifestResult
	Seal   ManifestSeal
}

// SessionRewriteOptions задаёт явные изменения полей при потоковом checkpoint.
// SourcePath разрешает изменение source binding; nil сохраняет прежний путь.
// Fields заменяет ограниченные дополнительные поля; nil значение удаляет поле.
// Поля состояния/preferences управляются edit, не Fields.
type SessionRewriteOptions struct {
	// SourcePath заменяет путь и разрешает явную смену source binding, nil сохраняет его.
	SourcePath *string
	// Fields заменяет дополнительные tags >3; nil значение удаляет прежнее поле.
	Fields map[uint32][]byte
}

// sessionCopy переносит поля через дисковый spool с hash-проверкой и явными заменами tags.
type sessionCopy struct {
	options    SessionRewriteOptions
	writer     *ManifestWriter
	spool      document.PageBackend
	edit       SessionEdit
	start, end uint64
	failure    error
	digest     hash.Hash
}

// BeginDocument начинает spool-диапазон документа id под ctx и сбрасывает
// hash; возвращает предыдущую ошибку staging либо отмену ctx.
func (s *sessionCopy) BeginDocument(ctx context.Context, id uint64) error {
	if s.failure != nil {
		return s.failure
	}
	s.start = s.end
	s.digest = sha256.New()
	return ctx.Err()
}

// write добавляет порцию в spool с проверкой short write и signed offset.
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

// Field сохраняет tag/byte offset/data/last как ограниченную spool-запись
// под ctx. Возвращает ошибку записи/отмены; payload не остаётся в RAM.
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

// copyDocument проверяет hash spool и сливает заменяемые/неизвестные tags в возрастающем порядке.
func (s *sessionCopy) copyDocument(ctx context.Context, state SessionDocument, prefs BufferPreferences) error {
	original := state
	if s.edit != nil {
		var err error
		state, prefs, err = s.edit(ctx, state, prefs)
		if err != nil {
			return err
		}
	}
	if state.Document.ID != original.Document.ID || s.options.SourcePath == nil && (state.Document.SourceID != original.Document.SourceID || state.Source != original.Source) {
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
	tags := make([]uint32, 0, len(s.options.Fields)+1)
	for tag := range s.options.Fields {
		tags = append(tags, tag)
	}
	if s.options.SourcePath != nil {
		tags = append(tags, SessionSourcePathField)
	}
	sort.Slice(tags, func(i, j int) bool { return tags[i] < tags[j] })
	replacementIndex := 0
	// Manifest требует возрастающих tags: новые поля сливаются с исходным
	// потоком по tag, а не дописываются после неизвестных расширений.
	replacements := func(through uint32) error {
		for replacementIndex < len(tags) && tags[replacementIndex] <= through {
			tag := tags[replacementIndex]
			replacementIndex++
			if tag == SessionSourcePathField {
				if state.Document.SourceID == 0 {
					continue
				}
				path := *s.options.SourcePath
				for offset := 0; offset < len(path); {
					end := min(offset+manifestPayloadBytes, len(path))
					if err := s.writer.WriteFieldChunk(ctx, tag, uint64(offset), []byte(path[offset:end]), end == len(path)); err != nil {
						return err
					}
					offset = end
				}
			} else if data := s.options.Fields[tag]; data != nil {
				if err := s.writer.WriteFieldBytes(ctx, tag, data); err != nil {
					return err
				}
			}
		}
		return nil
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
		if err := replacements(tag); err != nil {
			return err
		}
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
			if _, replace := s.options.Fields[tag]; replace || tag == SessionSourcePathField && s.options.SourcePath != nil {
				continue
			}
			err = s.writer.WriteFieldChunk(ctx, tag, position, payload[:length], header[4] == 1)
		}
		if err != nil {
			return err
		}
	}
	if !equalHashBytes(verify.Sum(nil), s.digest.Sum(nil)) {
		return ErrManifestCorrupt
	}
	if err := replacements(^uint32(0)); err != nil {
		return err
	}
	return s.writer.CommitDocument(ctx)
}

// CommitDocument применяет edit к state/prefs и пишет проверенный документ
// под ctx в новый manifest. Возвращает сохранённую ошибку staging/копирования.
func (s *sessionCopy) CommitDocument(ctx context.Context, state SessionDocument, prefs BufferPreferences) error {
	if s.failure != nil {
		return s.failure
	}
	s.failure = s.copyDocument(ctx, state, prefs)
	return s.failure
}

// RejectDocument пропускает отклонённый id/cause исходного документа.
// Возвращает собственную ошибку копирования s; исходный отказ виден в Source.
func (s *sessionCopy) RejectDocument(ctx context.Context, id uint64, cause error) error {
	return s.failure
}

// RewriteSession создаёт новый draft: source не изменяется ни при каком исходе.
// Compatible minor/Extra и каждый unknown field сохраняются побайтно. Spool и
// destination — отдельные пустые owned files, не source и не друг друга.
// Память O(1), диск O(input+output), один проход и один открытый spool. Неуспешный
// исход/Rejected требует обследования; наличие Seal само по себе не публикует draft.
func RewriteSession(ctx context.Context, source, destination, spool document.PageBackend, generation uint64, validate SessionValidator, edit SessionEdit) (RewriteResult, error) {
	return RewriteSessionWithOptions(ctx, source, destination, spool, generation, validate, edit, SessionRewriteOptions{})
}

// RewriteSessionWithOptions сохраняет совместимые неизвестные поля и header Extra.
// ctx управляет I/O; source неизменяем, destination/spool должны быть пустыми.
// generation=0 выбирает следующий номер header с проверкой переполнения.
// validate проверяет исходные ссылки; edit заменяет фиксированную metadata;
// options явно меняет путь/дополнительные поля. Возвращает seal проверенного draft
// либо ошибку схемы, порчи, ресурса или I/O без публикации destination.
func RewriteSessionWithOptions(ctx context.Context, source, destination, spool document.PageBackend, generation uint64, validate SessionValidator, edit SessionEdit, options SessionRewriteOptions) (result RewriteResult, failure error) {
	if ctx == nil || source == nil || destination == nil || spool == nil {
		return result, document.ErrInvalid
	}
	header, err := ReadManifestHeader(ctx, source)
	if err != nil {
		return result, err
	}
	for tag, data := range options.Fields {
		if tag <= SessionPreferencesField || len(data) > manifestPayloadBytes {
			return result, document.ErrInvalid
		}
	}
	if generation == 0 {
		if header.Generation == math.MaxUint64 {
			return result, document.ErrOverflow
		}
		generation = header.Generation + 1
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
	sink := &sessionCopy{writer: writer, spool: spool, edit: edit, options: options}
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

// BeginDocument принимает id при контрольном перечитывании и возвращает
// ошибку отмены ctx; staging на диск не создаёт.
func (sessionDiscard) BeginDocument(ctx context.Context, id uint64) error { return ctx.Err() }

// Field принимает tag/offset/data/last контрольного прохода без хранения.
// Возвращает ошибку отмены ctx; проверку формата выполняет reader.
func (sessionDiscard) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	return ctx.Err()
}

// CommitDocument принимает проверенные state/prefs без публикации.
// Возвращает ctx.Err для остановки контрольного чтения.
func (sessionDiscard) CommitDocument(ctx context.Context, state SessionDocument, prefs BufferPreferences) error {
	return ctx.Err()
}

// RejectDocument возвращает cause отклонённого id без сокрытия ошибки;
// ctx не используется, публикации при контрольном проходе нет.
func (sessionDiscard) RejectDocument(ctx context.Context, id uint64, cause error) error { return cause }
