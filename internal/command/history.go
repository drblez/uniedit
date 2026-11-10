package command

import (
	"context"
	"math"
	"strings"
	"unicode/utf8"
)

// historyEntry владеет одной admitted копией команды до закрытия сеанса.
type historyEntry struct {
	text    string
	release func()
}

// History хранит команды только текущего сеанса в owned памяти. Владелец
// сериализует методы и вызывает Close; текст не сериализуется и не журналируется.
type History struct {
	entries      []historyEntry
	cursor       int
	draft        string
	draftRelease func()
	admit        Admission
	closed       bool
}

// NewHistory создаёт пустую историю; admit допускает каждую owned копию и draft,
// возвращая release. Результат — новый session owner либо ErrSyntax при nil admit.
func NewHistory(admit Admission) (*History, error) {
	if admit == nil {
		return nil, ErrSyntax
	}
	return &History{admit: admit}, nil
}

// Append добавляет owned UTF-8 text после реального admission. ctx отменяет
// подготовку. Ошибка не изменяет прежние entries/cursor/draft; лимита длины или
// числа записей продукта нет. Повторные одинаковые команды остаются отдельными.
func (h *History) Append(ctx context.Context, text string) error {
	if h == nil || h.closed || ctx == nil || !utf8.ValidString(text) || uint64(len(text)) > (math.MaxUint64-1024)/12 {
		return ErrSyntax
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	release, err := h.admit(ctx, uint64(len(text))*12+1024)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrSyntax
	}
	accepted := false
	defer func() {
		if !accepted {
			release()
		}
	}()
	copyText := strings.Clone(text)
	if err := ctx.Err(); err != nil {
		return err
	}
	h.entries = append(h.entries, historyEntry{text: copyText, release: release})
	accepted = true
	h.cursor = len(h.entries)
	h.clearDraft()
	return nil
}

// Previous возвращает предыдущий текст/ok; у начала остаётся первая запись.
// current сохраняется как admitted draft при первом Up. ctx управляет подготовкой;
// ошибка оставляет cursor/draft прежними, пустая история возвращает ok=false.
func (h *History) Previous(ctx context.Context, current string) (string, bool, error) {
	if h == nil || h.closed || ctx == nil {
		return "", false, ErrSyntax
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if len(h.entries) == 0 {
		return "", false, nil
	}
	if h.cursor == len(h.entries) {
		if uint64(len(current)) > (math.MaxUint64-1024)/12 || !utf8.ValidString(current) {
			return "", false, ErrSyntax
		}
		release, err := h.admit(ctx, uint64(len(current))*12+1024)
		if err != nil {
			return "", false, err
		}
		if release == nil {
			return "", false, ErrSyntax
		}
		accepted := false
		defer func() {
			if !accepted {
				release()
			}
		}()
		copyDraft := strings.Clone(current)
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		h.clearDraft()
		h.draft = copyDraft
		h.draftRelease = release
		accepted = true
	}
	if h.cursor > 0 {
		h.cursor--
	}
	return h.entries[h.cursor].text, true, nil
}

// Next возвращает следующую запись либо исходный draft при достижении конца.
// ctx управляет отменой; после draft дальнейший Down возвращает ok=false.
func (h *History) Next(ctx context.Context) (string, bool, error) {
	if h == nil || h.closed || ctx == nil {
		return "", false, ErrSyntax
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if h.cursor >= len(h.entries) {
		return "", false, nil
	}
	h.cursor++
	if h.cursor == len(h.entries) {
		return h.draft, true, nil
	}
	return h.entries[h.cursor].text, true, nil
}

// clearDraft освобождает прежний owned draft после успешной новой команды.
func (h *History) clearDraft() {
	if h.draftRelease != nil {
		h.draftRelease()
	}
	h.draftRelease = nil
	h.draft = ""
}

// Close идемпотентно очищает все строки и освобождает admission leases текущего
// сеанса. После него история не используется; внешнего I/O или сохранения нет.
func (h *History) Close() {
	if h == nil || h.closed {
		return
	}
	for i := range h.entries {
		h.entries[i].release()
		h.entries[i] = historyEntry{}
	}
	h.entries = nil
	h.clearDraft()
	h.closed = true
}

// Complete возвращает owned список известных P1 имён с ASCII prefix без
// обращения к истории/файлам/shell. Неизвестный prefix даёт пустой результат.
func Complete(prefix string) []string {
	result := []string{}
	for _, name := range []Kind{Find, Change, Locate, Exclude, ResetExcluded, Columns, Only, Context} {
		if len(prefix) <= len(name) && strings.EqualFold(prefix, string(name)[:len(prefix)]) {
			result = append(result, string(name))
		}
	}
	return result
}
