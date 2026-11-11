package app

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// nativeSearchQuery содержит owned query/options после admitted порционного
// чтения native document. Pattern/Directory не попадают в диагностический error.
type nativeSearchQuery struct {
	// memory удерживает принятую память owned query до замены/закрытия документа.
	memory *worker.MemoryLease
	// Pattern читается отдельно от bounded JSON metadata, без IPC cutoff.
	Pattern string `json:"-"`
	// Replacement также читается отдельно; Units проверяют обе frozen строки.
	Replacement      string `json:"-"`
	PatternUnits     uint64 `json:"pattern_units"`
	ReplacementUnits uint64 `json:"replacement_units"`
	// CurrentDocument фиксирует текущий буфер для повтора исходного набора.
	CurrentDocument document.DocumentID `json:"-"`
	// Action next/all и Scope 1 current, 2 opened, 3 directory задают операцию.
	Action    string `json:"action"`
	Scope     uint8  `json:"scope"`
	Directory string `json:"directory"`
	Recursive bool   `json:"recursive"`
	// Encoding 0 BOM/UTF-8, 1 UTF-8, 2 UTF-8 BOM, 3/4 UTF-16 BOM, 5..8 legacy.
	Encoding      uint8  `json:"encoding"`
	Regexp        bool   `json:"regexp"`
	CaseSensitive bool   `json:"case"`
	WholeWord     bool   `json:"word"`
	BudgetSeconds uint64 `json:"budget_seconds"`
}

// promptSearch удерживает query document, пока Go не допустил память и не
// скопировал полные UTF-8 chunks. ctx задаёт отмену, r привязывает текущий вид,
// directory выбирает начальную дисковую область. Возвращает owned query, признак
// принятия либо ошибку; cancel/отказ не запускают поиск и освобождают native query.
func (o *desktopOwner) promptSearch(ctx context.Context, r *desktopRecord, directory bool) (answer nativeSearchQuery, accepted bool, failure error) {
	mode := uint64(0)
	if directory {
		mode = 1
	}
	return o.promptSearchMode(ctx, r, mode)
}

// promptSearchMode выбирает поиск (0/1) либо замену текущего root (2), сохраняя
// общий admitted query/replacement transfer без продуктового ограничения строки.
func (o *desktopOwner) promptSearchMode(ctx context.Context, r *desktopRecord, mode uint64) (answer nativeSearchQuery, accepted bool, failure error) {
	if mode > 10 || mode >= 2 && mode != 9 && r == nil {
		return answer, false, ErrInvalid
	}
	request := qt.Request{Kind: qt.SearchDialogCommand}
	if r != nil {
		request = o.request(r, qt.SearchDialogCommand)
	}
	request.Arg0 = mode
	var selection []byte
	if r != nil && mode <= 2 {
		var err error
		if selection, err = o.searchSelection(ctx, r); err != nil {
			return answer, false, err
		}
	}
	first := selection[:min(len(selection), qt.MaxPayloadBytes)]
	request.Arg1 = uint64(len(selection))
	ack, err := o.client.Call(ctx, request, first)
	if err != nil {
		return answer, false, err
	}
	token := ack.RequestID
	defer func() {
		cleanup, cancel := worker.Detached(ctx)
		defer cancel()
		_, err := o.client.Call(cleanup, qt.Request{Kind: qt.SearchResolveCommand, Arg0: token, Arg1: 2}, nil)
		if !qt.IsStatus(err, qt.StaleHandle) {
			failure = errors.Join(failure, err)
		}
	}()
	// Остаток выделения передаётся порциями; панель показывается после последней.
	for offset := len(first); offset < len(selection); {
		part := request
		part.Flags, part.Arg0, part.Arg1 = 1, token, uint64(offset)
		end := offset + min(len(selection)-offset, qt.MaxPayloadBytes)
		if _, err = o.client.Call(ctx, part, selection[offset:end]); err != nil {
			return answer, false, err
		}
		offset = end
	}
	// Один ответ завершает transfer; повторного запроса допуска по памяти нет.
	var event qt.Event
	select {
	case <-ctx.Done():
		return answer, false, ctx.Err()
	case event = <-o.prompts:
	}
	if event.Kind != qt.SearchQueryEvent || event.Payload != 0 || event.Status != qt.OK || event.RequestID != token || event.View != request.View || event.DocumentID != request.DocumentID || event.Revision != request.ExpectedRevision || event.WindowGeneration != request.WindowGeneration || event.Arg0 > 1 {
		return answer, false, ErrInvalid
	}
	if event.Arg0 == 0 {
		return answer, false, nil
	}
	upper := event.Arg1
	if upper%4 != 0 || upper > uint64(math.MaxInt)-(2<<20) {
		return answer, false, worker.ErrNoMemory
	}
	credit := upper + 2<<20
	lease, err := o.admitSearchQuery(ctx, credit)
	if err != nil {
		return answer, false, err
	}
	answer, err = o.readSearchQuery(ctx, token, upper, credit)
	if err != nil {
		lease.Release()
		return answer, false, err
	}
	_, err = o.client.Call(ctx, qt.Request{Kind: qt.SearchResolveCommand, Arg0: token}, nil)
	if err != nil {
		lease.Release()
		return answer, false, err
	}
	answer.memory = lease
	return answer, true, nil
}

// maxSearchSelection ограничивает выделенный блок, подставляемый в поле запроса:
// больший блок оставляет поле пустым, чтобы не копировать в панель гигабайтное
// выделение целиком.
const maxSearchSelection = 1 << 20

// errSearchSelectionLarge прекращает чтение выделения сверх maxSearchSelection.
var errSearchSelectionLarge = errors.New("выделение больше предела поля запроса")

// searchSelection возвращает выделенный блок текущего вида для поля запроса либо
// nil, если выделения нет или оно больше maxSearchSelection.
func (o *desktopOwner) searchSelection(ctx context.Context, r *desktopRecord) ([]byte, error) {
	stream, selected, err := o.selectionStream(r)
	if err != nil || !selected {
		return nil, err
	}
	var text []byte
	err = stream(ctx, func(data []byte) error {
		if len(text)+len(data) > maxSearchSelection {
			return errSearchSelectionLarge
		}
		text = append(text, data...)
		return nil
	})
	if errors.Is(err, errSearchSelectionLarge) {
		return nil, nil
	}
	return text, err
}

// admitSearchQuery учитывает aggregate peak native chunks/owned payload/Go builder
// до первой materialize аллокации. Запрос поиска не отклоняется допуском по
// памяти: ошибка возможна только при отмене ctx.
func (o *desktopOwner) admitSearchQuery(ctx context.Context, credit uint64) (*worker.MemoryLease, error) {
	return o.governor.Reserve(ctx, worker.ViewportRole, worker.Editing, worker.PeakEstimate{Known: true, GoBuffers: credit}, time.Now())
}

// searchReplyBytes копирует и всегда освобождает bounded owned ACK payload.
func searchReplyBytes(event qt.Event) ([]byte, error) {
	if event.Payload == 0 {
		return nil, nil
	}
	bytes, err := qt.ReadPayload(event.Payload, 0, qt.MaxPayloadBytes)
	return bytes, errors.Join(err, qt.FreePayload(event.Payload))
}

// readSearchQuery читает frozen query после выданного credit. Unicode cursor
// измеряется UTF-16 units и проверяется независимо от размера UTF-8 chunks.
func (o *desktopOwner) readSearchQuery(ctx context.Context, token, upper, credit uint64) (nativeSearchQuery, error) {
	var answer nativeSearchQuery
	if upper%4 != 0 || upper > uint64(math.MaxInt)-(2<<20) || credit < upper+(2<<20) {
		return answer, ErrInvalid
	}
	metadata, err := o.client.Call(ctx, qt.Request{Kind: qt.SearchGrantCommand, Arg0: token, Arg1: credit}, nil)
	if err != nil {
		return answer, err
	}
	bytes, err := searchReplyBytes(metadata)
	if err != nil {
		return answer, err
	}
	if !utf8.Valid(bytes) || json.Unmarshal(bytes, &answer) != nil || answer.Action != "next" && answer.Action != "all" && answer.Action != "replace" || answer.Scope < 1 || answer.Scope > 3 || answer.Encoding > 8 || answer.BudgetSeconds == 0 || answer.BudgetSeconds > math.MaxInt64/uint64(time.Second) {
		return answer, ErrInvalid
	}
	if answer.Action != "replace" && answer.PatternUnits == 0 && answer.ReplacementUnits == 0 {
		answer.PatternUnits = upper / 4
	}
	if answer.PatternUnits > upper/4 || answer.ReplacementUnits > upper/4-answer.PatternUnits || answer.PatternUnits+answer.ReplacementUnits != upper/4 || answer.Action != "replace" && answer.ReplacementUnits != 0 || answer.Action == "replace" && answer.Scope != 1 {
		return answer, ErrInvalid
	}
	answer.Pattern, err = o.readSearchField(ctx, token, qt.SearchReadCommand, answer.PatternUnits)
	if err != nil {
		return answer, err
	}
	if answer.Action == "replace" {
		answer.Replacement, err = o.readSearchField(ctx, token, qt.ReplacementReadCommand, answer.ReplacementUnits)
		if err != nil {
			return answer, err
		}
	}
	if !answer.Regexp && answer.Pattern == "" {
		return answer, ErrInvalid
	}
	return answer, nil
}

// readSearchField проверяет независимый UTF-16 cursor одного admitted поля.
func (o *desktopOwner) readSearchField(ctx context.Context, token uint64, command uint32, totalUnits uint64) (string, error) {
	if totalUnits > uint64(math.MaxInt)/4 {
		return "", ErrInvalid
	}
	upper := totalUnits * 4
	var pattern strings.Builder
	pattern.Grow(int(upper))
	cursor := uint64(0)
	for {
		event, err := o.client.Call(ctx, qt.Request{Kind: command, Arg0: token, Arg1: cursor}, nil)
		if err != nil {
			return "", err
		}
		chunk, err := searchReplyBytes(event)
		if err != nil {
			return "", err
		}
		if len(chunk) > 64<<10 || !utf8.Valid(chunk) || event.Arg0 < cursor || event.Arg0 > upper/4 || event.Arg1 > 1 || event.Arg0 == cursor && event.Arg1 == 0 || uint64(pattern.Len())+uint64(len(chunk)) > upper {
			return "", ErrInvalid
		}
		units := uint64(0)
		for _, r := range string(chunk) {
			units++
			if r > 0xffff {
				units++
			}
		}
		if units != event.Arg0-cursor {
			return "", ErrInvalid
		}
		pattern.Write(chunk)
		cursor = event.Arg0
		if event.Arg1 == 1 {
			if cursor != upper/4 {
				return "", ErrInvalid
			}
			break
		}
	}
	return pattern.String(), nil
}
