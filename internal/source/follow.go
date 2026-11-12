package source

import (
	"context"
	"errors"
	"io"
	"math"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// FollowEventKind различает изменение объекта/имени и ошибку наблюдения.
type FollowEventKind string

const (
	// FollowUnchanged означает отсутствие новых доступных bytes.
	FollowUnchanged FollowEventKind = "Unchanged"
	// FollowAppend передаёт очередную ограниченную порцию того же поколения.
	FollowAppend FollowEventKind = "Append"
	// FollowTruncated требует нового поколения после уменьшения исходного файла.
	FollowTruncated FollowEventKind = "Truncated"
	// FollowReplaced требует нового поколения при замене имени/перезаписи объекта.
	FollowReplaced FollowEventKind = "Replaced"
	// FollowMissing означает отсутствие пути, а не отказ stat/read.
	FollowMissing FollowEventKind = "Missing"
	// FollowReadFailed сохраняет последнее подтверждённое состояние при ошибке I/O.
	FollowReadFailed FollowEventKind = "ReadFailed"
	// FollowStopped подтверждает явное отключение дальнейшего наблюдения.
	FollowStopped FollowEventKind = "Stopped"
)

// FollowInput закрепляет один открытый fd и независимо проверяемый путь.
// Реальный adapter выполняет все методы в controlled readonly worker.
type FollowInput interface {
	ReadAtBackend
	// Descriptor получает ctx и возвращает metadata того же открытого объекта/ошибку.
	Descriptor(context.Context) (Metadata, error)
	// Path получает ctx и возвращает metadata текущего имени, found и ошибку stat.
	// found=false при nil error означает Missing; файл по пути здесь не подменяется.
	Path(context.Context) (metadata Metadata, found bool, err error)
}

// FollowUpdate связывает показанные данные только с Current; Next — кандидат
// нового поколения, который нельзя склеивать со старым до явного Bind.
type FollowUpdate struct {
	// Kind — явное событие; Enabled выключается только Stop.
	Kind    FollowEventKind
	Enabled bool
	// Current относится к уже принятому потоку, Next ненулевой при NeedsRebind.
	Current, Next SourceVersion
	NeedsRebind   bool
	// Offset — обработанный raw prefix, включая переносимые bytes decoder.
	Offset uint64
	// PendingBytes/CR/Line сохраняют незавершённый scalar/CRLF/конечную строку.
	PendingBytes           uint8
	PendingCR, PendingLine bool
}

// Follow — однопоточный state machine без собственного timer/горутины.
// Poll имеет ограниченную порцию; GUI coordinator выбирает период, автопрокрутку
// и владение fd. Snapshot не требует готового полного индекса.
type Follow struct {
	// state/format принадлежат одному источнику; decoder/lines — последний commit.
	state   FollowUpdate
	format  document.Format
	decoder DecoderState
	lines   LineState
}

// NewFollow создаёт наблюдение version в strict format с raw offset 0.
// version — проверенный source snapshot, format — выбранная кодировка/BOM/EOL.
// Возвращает state либо ошибку параметров; чтения/timer/открытия fd нет.
func NewFollow(version SourceVersion, format document.Format) (*Follow, error) {
	if version.Validate() != nil || format.Validate() != nil {
		return nil, ErrInvalidSource
	}
	decoder, err := NewDecoder(format.Encoding, format.BOM)
	if err != nil {
		return nil, err
	}
	preamble, err := Preamble(format)
	if err != nil {
		return nil, err
	}
	return &Follow{state: FollowUpdate{Kind: FollowUnchanged, Enabled: true, Current: version}, format: format, decoder: decoder.Checkpoint(), lines: NewLineCounter(1, uint64(len(preamble))).State()}, nil
}

// Snapshot возвращает копию численного состояния, не текст и не указатель на fd.
// Показанный Current не меняется от одного обнаружения Next до успешного Bind.
func (f *Follow) Snapshot() FollowUpdate {
	if f == nil {
		return FollowUpdate{}
	}
	return f.state
}

// Stop прекращает будущие Poll, возвращая прежний offset и число недекодированных
// bytes для явного предупреждения. Незавершённый scalar не заменяется/не теряется.
func (f *Follow) Stop() FollowUpdate {
	if f == nil {
		return FollowUpdate{Kind: FollowStopped}
	}
	f.state.Enabled = false
	f.state.Kind = FollowStopped
	return f.state
}

// Bind принимает заново открытый и проверенный version/format после Truncated
// либо Replaced. Identity/generation должны совпасть с Next; актуальный размер
// может измениться до reopen. Возвращает ошибку без смены состояния при отказе.
// Caller закрывает прежний fd после Close/Wait, затем передаёт новый FollowInput.
func (f *Follow) Bind(version SourceVersion, format document.Format) error {
	if f == nil || !f.state.Enabled || !f.state.NeedsRebind || version.Validate() != nil || version.Generation != f.state.Next.Generation || version.Identity != f.state.Next.Identity {
		return ErrInvalidSource
	}
	next, err := NewFollow(version, format)
	if err != nil {
		return err
	}
	*f = *next
	return nil
}

// followMetadata проверяет тип/идентичность без использования пути в диагностике.
func followMetadata(m Metadata) bool {
	return m.Regular && !m.LinksFollowed && m.Permissions.Readable && m.Identity.Validate() == nil && m.Size <= math.MaxInt64 && m.Modified.Nanoseconds < 1_000_000_000 && (!m.HasFullHash && m.FullHash == [32]byte{} || m.HasFullHash)
}

// followVersionOf переносит только проверенные scalar сведения в source snapshot.
func followVersionOf(m Metadata, generation uint64) SourceVersion {
	return SourceVersion{Generation: generation, Identity: m.Identity, Size: m.Size, Modified: m.Modified, HasFullHash: m.HasFullHash, FullHash: m.FullHash}
}

// failed сохраняет decoder/offset; ошибка emit также оставляет всю порцию draft.
func (f *Follow) failed(err error) (FollowUpdate, error) {
	f.state.Kind = FollowReadFailed
	return f.state, err
}

// change публикует отдельное Next поколение, не читая bytes подменённого файла.
func (f *Follow) change(kind FollowEventKind, m Metadata) (FollowUpdate, error) {
	if f.state.Current.Generation == math.MaxUint64 {
		return f.failed(ErrNaturalLimit)
	}
	f.state.Kind = kind
	f.state.Next = followVersionOf(m, f.state.Current.Generation+1)
	f.state.NeedsRebind = true
	return f.state, nil
}

// Poll наблюдает descriptor и путь и декодирует максимум 64 КиБ raw за вызов.
// ctx управляет отменой/I/O; input и emit заимствуются. emit получает проекцию
// UTF-8 порциями ≤64 КиБ как draft, который caller публикует только при nil error.
// Возвращает явное событие/состояние и ошибку; ошибка не продвигает offset/codec.
// Неполный конечный scalar/CR ждёт дописывания: final decode не вызывается.
func (f *Follow) Poll(ctx context.Context, input FollowInput, emit func([]byte) error) (FollowUpdate, error) {
	if f == nil || ctx == nil || input == nil || emit == nil {
		return FollowUpdate{}, ErrInvalidSource
	}
	if err := ctx.Err(); err != nil {
		return f.state, err
	}
	if !f.state.Enabled || f.state.NeedsRebind {
		return f.state, nil
	}
	descriptor, err := input.Descriptor(ctx)
	if err != nil {
		return f.failed(err)
	}
	path, found, err := input.Path(ctx)
	if err != nil {
		return f.failed(err)
	}
	if !found {
		f.state.Kind = FollowMissing
		return f.state, nil
	}
	if !followMetadata(descriptor) || !followMetadata(path) {
		return f.failed(ErrInvalidSource)
	}
	if path.Identity != f.state.Current.Identity {
		return f.change(FollowReplaced, path)
	}
	if descriptor.Identity != f.state.Current.Identity {
		return f.failed(ErrStaleSource)
	}
	if descriptor.Size < f.state.Current.Size || descriptor.Size < f.state.Offset || path.Size < f.state.Current.Size {
		return f.change(FollowTruncated, path)
	}
	// Совпавший размер с новым mtime не доказывает append. Перезаписанный prefix
	// получает новую версию даже при сохранённом inode; старый текст остаётся старым.
	if descriptor.Size == f.state.Current.Size && descriptor.Modified != f.state.Current.Modified || path.Size == descriptor.Size && path.Modified != descriptor.Modified {
		return f.change(FollowReplaced, path)
	}
	if descriptor.Size == f.state.Offset {
		f.state.Kind = FollowUnchanged
		return f.state, nil
	}
	count := min(uint64(64<<10), descriptor.Size-f.state.Offset)
	data := make([]byte, int(count))
	n, err := input.ReadAt(ctx, data, int64(f.state.Offset))
	if err != nil && !errors.Is(err, io.EOF) {
		return f.failed(err)
	}
	if uint64(n) != count {
		return f.failed(ErrStaleSource)
	}
	decoder, err := RestoreDecoder(f.decoder)
	if err != nil {
		return f.failed(err)
	}
	lines, err := RestoreLineCounter(f.lines)
	if err != nil {
		return f.failed(err)
	}
	buffer := make([]byte, 0, 64<<10)
	flush := func() error {
		if len(buffer) == 0 {
			return ctx.Err()
		}
		if err := emit(buffer); err != nil {
			return err
		}
		buffer = buffer[:0]
		return ctx.Err()
	}
	// Недопустимые единицы выдаются байтами проекции сразу; ждут дописывания
	// только корректный незавершённый символ, нечётный байт и старший суррогат.
	err = decoder.Feed(ctx, data, false, func(r DecodedRune) error {
		if _, _, err := lines.Feed(r); err != nil {
			return err
		}
		if len(buffer)+r.Len() > cap(buffer) {
			if err := flush(); err != nil {
				return err
			}
		}
		buffer = r.AppendUTF8(buffer)
		return nil
	})
	if err != nil {
		return f.failed(err)
	}
	if err = flush(); err != nil {
		return f.failed(err)
	}
	version := followVersionOf(descriptor, f.state.Current.Generation)
	if descriptor.Size == f.state.Current.Size && descriptor.Modified == f.state.Current.Modified && f.state.Current.HasFullHash && !version.HasFullHash {
		version.HasFullHash = true
		version.FullHash = f.state.Current.FullHash
	}
	f.decoder, f.lines = decoder.Checkpoint(), lines.State()
	f.state.Kind, f.state.Current, f.state.Offset = FollowAppend, version, f.decoder.InputOffset
	f.state.PendingBytes, f.state.PendingCR = f.decoder.CarryBytes, f.lines.PendingCR
	f.state.PendingLine = f.state.Offset == version.Size && (f.state.PendingBytes > 0 || f.state.PendingCR || f.lines.NextRaw > f.lines.LineStart)
	return f.state, nil
}

// ObserveTail наблюдает актуальный конец живого файла для ленивого Browse.
// ctx управляет отменой, input заимствуется на время вызова. Возвращает событие
// append/rotation/truncate либо ошибку, сохраняя прежний вид до публикации.
// Поток bytes не выдаётся: после обычной порции ≤64 КиБ большой backlog
// пропускается до проверенного EOF с чтением ≤12 последних bytes. Decoder
// сохраняет неполный scalar/CR; промежуточный текст читается viewport по запросу.
// Поэтому скорость writer не ограничивается скоростью последовательного decode.
func (f *Follow) ObserveTail(ctx context.Context, input FollowInput) (FollowUpdate, error) {
	update, err := f.Poll(ctx, input, func([]byte) error { return ctx.Err() })
	if err != nil || update.Kind != FollowAppend || update.NeedsRebind || update.Offset >= update.Current.Size {
		return update, err
	}
	tail, err := NewFollowTail(ctx, input, update.Current, f.format)
	if err != nil {
		return f.failed(err)
	}
	*f = *tail
	f.state.Kind = FollowAppend
	return f.state, nil
}

// NewFollowTail начинает наблюдение у текущего EOF без прохода по всему файлу.
// ctx/reader заимствуются до возврата, version/format закрепляют snapshot.
// Читает ≤12 последних bytes для переноса незавершённого UTF-8/UTF-16/CRLF;
// возвращает state с Offset=Size и неизвестными глобальными номерами строк.
// Caller отдельно сверяет metadata и выбирает автопрокрутку; полного индекса нет.
func NewFollowTail(ctx context.Context, reader ReadAtBackend, version SourceVersion, format document.Format) (*Follow, error) {
	f, err := NewFollow(version, format)
	if err != nil {
		return nil, err
	}
	if ctx == nil || reader == nil {
		return nil, ErrInvalidSource
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	preamble, err := Preamble(format)
	if err != nil || version.Size < uint64(len(preamble)) {
		return nil, ErrBOM
	}
	bom := uint64(len(preamble))
	start := version.Size - min(version.Size-bom, uint64(10))
	if format.Encoding == document.UTF16LE || format.Encoding == document.UTF16BE {
		start -= (start - bom) % 2
	}
	data := make([]byte, version.Size-start)
	if len(data) > 0 {
		n, e := reader.ReadAt(ctx, data, int64(start))
		if e != nil && !errors.Is(e, io.EOF) {
			return nil, e
		}
		if n != len(data) {
			return nil, ErrStaleSource
		}
		if format.Encoding == document.UTF8 && start > bom {
			for len(data) > 0 && !utf8.RuneStart(data[0]) {
				data = data[1:]
				start++
			}
		}
		if (format.Encoding == document.UTF16LE || format.Encoding == document.UTF16BE) && start > bom && len(data) >= 2 {
			value := uint16(data[0]) | uint16(data[1])<<8
			if format.Encoding == document.UTF16BE {
				value = uint16(data[1]) | uint16(data[0])<<8
			}
			if value >= 0xdc00 && value <= 0xdfff {
				data = data[2:]
				start += 2
			}
		}
	}
	decoder, err := NewPieceDecoder(format.Encoding, start)
	if err != nil {
		return nil, err
	}
	lines := NewLineCounter(1, start)
	if err = decoder.Feed(ctx, data, false, func(r DecodedRune) error { _, _, e := lines.Feed(r); return e }); err != nil {
		return nil, err
	}
	f.decoder, f.lines = decoder.Checkpoint(), lines.State()
	f.state.Offset = version.Size
	f.state.PendingBytes, f.state.PendingCR = f.decoder.CarryBytes, f.lines.PendingCR
	f.state.PendingLine = f.state.PendingBytes > 0 || f.state.PendingCR || f.lines.NextRaw > f.lines.LineStart
	return f, nil
}
