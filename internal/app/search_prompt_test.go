package app

import (
	"strings"
	"testing"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// queryReplyNative моделирует только admitted ACK transfer; настоящий Qt sender
// проверяется native search_dialog suite. Каждый payload имеет реальное C ABI владение.
type queryReplyNative struct {
	client    *qt.Client
	text      string
	cursor    uint64
	offset    int
	badCursor bool
	owned     []qt.Handle
	// metadata/replacement описывают независимые поля нового query transfer.
	metadata    string
	replacement *queryReplyNative
}

// Submit отвечает синхронно в buffered receipt, не создавая фоновых горутин.
func (f *queryReplyNative) Submit(request qt.Request) error {
	if request.Kind == qt.ReplacementReadCommand && f.replacement != nil {
		return f.replacement.Submit(request)
	}
	event := qt.Event{Kind: qt.Acknowledged, RequestID: request.ID, Status: qt.OK}
	var bytes []byte
	if request.Kind == qt.SearchGrantCommand {
		bytes = []byte(`{"action":"all","scope":1,"directory":"","recursive":false,"encoding":0,"regexp":false,"case":true,"word":false,"budget_seconds":30}`)
		if f.metadata != "" {
			bytes = []byte(f.metadata)
		}
	} else {
		end := min(len(f.text), f.offset+(64<<10))
		for end < len(f.text) && !utf8.RuneStart(f.text[end]) {
			end--
		}
		bytes = []byte(f.text[f.offset:end])
		for _, r := range string(bytes) {
			f.cursor++
			if r > 0xffff {
				f.cursor++
			}
		}
		f.offset = end
		event.Arg0 = f.cursor
		if f.badCursor {
			event.Arg0++
		}
		if end == len(f.text) {
			event.Arg1 = 1
		}
	}
	if len(bytes) > 0 {
		handle, err := qt.NewPayload(bytes)
		if err != nil {
			return err
		}
		event.Payload = handle
		f.owned = append(f.owned, handle)
	}
	f.client.Deliver(event)
	return nil
}

// TestReplacementTransferHasIndependentUnicodeCursor проверяет полный шаблон
// больше одного IPC кадра и обязательное освобождение обоих owned потоков.
func TestReplacementTransferHasIndependentUnicodeCursor(t *testing.T) {
	template := strings.Repeat("я", 150000) + "$1\n"
	f := &queryReplyNative{text: "🙂", metadata: `{"action":"replace","scope":1,"encoding":0,"regexp":true,"case":true,"budget_seconds":30,"pattern_units":2,"replacement_units":150003}`}
	f.client = qt.NewClient(f, nil)
	f.replacement = &queryReplyNative{client: f.client, text: template}
	o := desktopOwner{client: f.client}
	upper := uint64(150005 * 4)
	q, err := o.readSearchQuery(t.Context(), 3, upper, upper+(2<<20))
	if err != nil || q.Pattern != "🙂" || q.Replacement != template || f.cursor != 2 || f.replacement.cursor != 150003 {
		t.Fatal("query fields", q.Pattern, len(q.Replacement), err)
	}
	for _, receiver := range []*queryReplyNative{f, f.replacement} {
		for _, h := range receiver.owned {
			if _, err := qt.ReadPayload(h, 0, 1); err == nil {
				t.Fatal("owned replacement chunk retained")
			}
		}
	}
}

// TestSearchQueryTransferExceedsTransportFrame проверяет >256 КиБ запроса,
// Unicode cursor и освобождение всех порций; граница IPC не становится лимитом query.
func TestSearchQueryTransferExceedsTransportFrame(t *testing.T) {
	text := strings.Repeat("A", 16383) + "🙂" + strings.Repeat("я", 150000)
	f := &queryReplyNative{text: text}
	f.client = qt.NewClient(f, nil)
	owner := desktopOwner{client: f.client}
	units := uint64(0)
	for _, r := range text {
		units++
		if r > 0xffff {
			units++
		}
	}
	query, err := owner.readSearchQuery(t.Context(), 77, units*4, units*4+(2<<20))
	if err != nil || query.Pattern != text || f.offset != len(text) {
		t.Fatal(len(query.Pattern), len(text), err)
	}
	for _, handle := range f.owned {
		if _, err := qt.ReadPayload(handle, 0, 1); err == nil {
			t.Fatal("owned chunk не освобождён")
		}
	}
}

// TestSearchQueryTransferRejectsWrongUTF16Cursor не допускает тихую потерю текста
// при несоответствии cursor фактическому UTF-8 содержимому кадра.
func TestSearchQueryTransferRejectsWrongUTF16Cursor(t *testing.T) {
	f := &queryReplyNative{text: "🙂", badCursor: true}
	f.client = qt.NewClient(f, nil)
	owner := desktopOwner{client: f.client}
	if _, err := owner.readSearchQuery(t.Context(), 1, 8, 8+(2<<20)); err == nil {
		t.Fatal("неверный cursor принят")
	}
	for _, handle := range f.owned {
		if _, err := qt.ReadPayload(handle, 0, 1); err == nil {
			t.Fatal("malformed chunk не освобождён")
		}
	}
}
