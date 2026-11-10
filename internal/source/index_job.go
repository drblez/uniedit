package source

import (
	"context"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// ErrIndexPaused отличает уступку необязательного фона от ошибки источника.
var ErrIndexPaused = errors.New("фоновый индекс приостановлен")

// IndexRecorder принимает уже полученные decoder/line states без второго чтения.
// Кэш ограничен SparseIndex; отсутствие опоры сохраняет обычное необходимое чтение.
type IndexRecorder struct {
	index  *SparseIndex
	origin AnchorOrigin
	last   uint64
	seen   bool
}

// NewIndexRecorder связывает index с проверенным origin. Возвращает recorder
// либо ошибку принадлежности; source bytes не читаются и массив опор не создаётся.
func NewIndexRecorder(index *SparseIndex, origin AnchorOrigin) (*IndexRecorder, error) {
	if index == nil || origin.validate() != nil || !index.origin.equal(origin) {
		return nil, ErrInvalidSource
	}
	return &IndexRecorder{index: index, origin: origin}, nil
}

// Observe принимает заимствованные состояния того же уже выполненного чтения.
// force закрепляет последнюю/порционную опору; иначе шаг примерно 1 МиБ.
// Возвращает ошибку координат/версии, не выполняет I/O и не подтверждает EOF.
func (r *IndexRecorder) Observe(decoder DecoderState, lines LineState, force bool) error {
	if r == nil || r.index == nil || decoder.InputOffset < r.last || r.origin.SourceVersion.Generation != 0 && decoder.InputOffset > r.origin.SourceVersion.Size {
		return ErrInvalidSource
	}
	anchor := SparseAnchor{Origin: r.origin, RawOffset: decoder.InputOffset, UTF8Offset: decoder.UTF8Offset, CompletedLines: document.Count{Known: true, Value: lines.Line - 1}, CurrentLineStart: lines.LineStart, Decoder: decoder, Lines: lines, PendingCR: lines.PendingCR}
	if lines.Line == 0 || anchor.Validate() != nil {
		return ErrInvalidSource
	}
	if !force && r.seen && decoder.InputOffset-r.last < 1<<20 {
		return nil
	}
	if err := r.index.Add(anchor); err != nil {
		return err
	}
	r.last, r.seen = decoder.InputOffset, true
	return nil
}

// IndexProgress отражает прочитанное, а не выдуманные totals незавершённого файла.
type IndexProgress struct {
	// Processed/Next позволяют продолжить после паузы без повторного prepass.
	Processed uint64
	Next      *SparseAnchor
	// Ready устанавливается после EOF/Verify; totals до этого явно неизвестны.
	Ready                 bool
	UTF8Bytes, LineBreaks document.Count
}

// IndexJob — явно запрошенный необязательный проход одного source snapshot.
// Он не является предусловием открытия/поиска; foreground чтение создаёт опоры
// напрямую через IndexRecorder. Собственных goroutines/timers здесь нет.
type IndexJob struct {
	// Reader/Version/Format относятся к одному проверенному immutable snapshot.
	Reader  ReadAtBackend
	Version SourceVersion
	Format  document.Format
	// Index — bounded удаляемый кэш; Policy nil означает только явный вызов caller.
	Index  *SparseIndex
	Policy *IndexPolicy
	// Manual разрешает явно запрошенный проход до A/B оценки; Foreground всё равно уступает.
	Manual bool
	// Verify проверяет fd/путь до работы и после очередного МиБ/EOF.
	Verify func(context.Context) error
	// Progress получает численные значения после порции; ошибка останавливает Run.
	Progress func(IndexProgress) error
}

// Run пополняет опоры порциями ≤64 КиБ, проверяя ctx/Policy до каждого ReadAt.
// resume — проверенная опора того же snapshot либо nil; reader/index заимствуются.
// Возвращает последний progress/ошибку. Отмена/пауза не выдаётся за Ready, прежние
// опоры сохраняются; перед обычной операцией этот проход не вызывается автоматически.
func (j IndexJob) Run(ctx context.Context, resume *SparseAnchor) (report IndexProgress, failure error) {
	if ctx == nil || j.Reader == nil || j.Index == nil || j.Verify == nil || j.Version.Validate() != nil || j.Format.Validate() != nil {
		return report, ErrInvalidSource
	}
	origin := AnchorOrigin{SourceVersion: j.Version}
	recorder, err := NewIndexRecorder(j.Index, origin)
	if err != nil {
		return report, err
	}
	if j.paused() {
		return report, ErrIndexPaused
	}
	if err = j.Verify(ctx); err != nil {
		return report, err
	}
	decoder, err := NewDecoder(j.Format.Encoding, j.Format.BOM)
	if err != nil {
		return report, err
	}
	preamble, err := Preamble(j.Format)
	if err != nil {
		return report, err
	}
	lines := NewLineCounter(1, uint64(len(preamble)))
	if resume != nil {
		if resume.Validate() != nil || !resume.Origin.equal(origin) || resume.RawOffset > j.Version.Size || !resume.CompletedLines.Known || !resume.UTF8Offset.Known || resume.Decoder.Encoding != j.Format.Encoding || resume.Decoder.BOM != j.Format.BOM {
			return report, ErrInvalidSource
		}
		decoder, err = RestoreDecoder(resume.Decoder)
		if err != nil {
			return report, err
		}
		lines, err = RestoreLineCounter(resume.Lines)
		if err != nil {
			return report, err
		}
		report.Processed = resume.RawOffset
		recorder.last, recorder.seen = resume.RawOffset, true
		if resume.RawOffset == j.Version.Size && resume.Decoder.Finished && resume.Lines.Finished {
			report.Ready = true
			report.UTF8Bytes = resume.UTF8Offset
			report.LineBreaks = resume.CompletedLines
			copy := *resume
			report.Next = &copy
			return report, nil
		}
	}
	buffer := make([]byte, 64<<10)
	lastVerified := report.Processed
	for report.Processed < j.Version.Size {
		if err = ctx.Err(); err != nil {
			return report, err
		}
		if j.paused() {
			return report, ErrIndexPaused
		}
		count := min(uint64(len(buffer)), j.Version.Size-report.Processed)
		n, readErr := j.Reader.ReadAt(ctx, buffer[:count], int64(report.Processed))
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return report, readErr
		}
		if uint64(n) != count {
			return report, ErrStaleSource
		}
		final := report.Processed+count == j.Version.Size
		if err = decoder.Feed(ctx, buffer[:n], final, func(r DecodedRune) error { _, _, err := lines.Feed(r); return err }); err != nil {
			return report, err
		}
		report.Processed += count
		if final {
			if _, _, err = lines.Finish(); err != nil {
				return report, err
			}
		}
		state, line := decoder.Checkpoint(), lines.State()
		anchor := SparseAnchor{Origin: origin, RawOffset: state.InputOffset, UTF8Offset: state.UTF8Offset, CompletedLines: document.Count{Known: true, Value: line.Line - 1}, CurrentLineStart: line.LineStart, Decoder: state, Lines: line, PendingCR: line.PendingCR}
		if err = anchor.Validate(); err != nil {
			return report, err
		}
		report.Next = &anchor
		if err = recorder.Observe(state, line, final); err != nil {
			return report, err
		}
		if final || report.Processed-lastVerified >= 1<<20 {
			if err = j.Verify(ctx); err != nil {
				return report, err
			}
			lastVerified = report.Processed
		}
		if j.Progress != nil {
			if err = j.Progress(report); err != nil {
				return report, err
			}
		}
	}
	if j.Version.Size == 0 {
		if err = decoder.Feed(ctx, nil, true, func(DecodedRune) error { return ErrInvalidSource }); err != nil {
			return report, err
		}
		if _, _, err = lines.Finish(); err != nil {
			return report, err
		}
		if err = j.Verify(ctx); err != nil {
			return report, err
		}
	}
	if err = ctx.Err(); err != nil {
		return report, err
	}
	report.Ready = true
	report.UTF8Bytes = decoder.Checkpoint().UTF8Offset
	report.LineBreaks = document.Count{Known: true, Value: lines.State().Line - 1}
	return report, nil
}

// paused не путает явный запрос пользователя с автоматическим фоном.
func (j IndexJob) paused() bool {
	if j.Policy == nil {
		return false
	}
	state := j.Policy.Snapshot()
	return !state.Allowed && (!j.Manual || state.Reason == "Foreground")
}
