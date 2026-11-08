package diagnostics_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
)

type memorySink struct {
	bytes.Buffer
	fault error
}

func (sink *memorySink) WriteEvent(_ context.Context, value []byte) error {
	if sink.fault != nil {
		return sink.fault
	}
	_, err := sink.Write(value)
	return err
}

func TestRingAndMetricsHaveBoundedLabels(t *testing.T) {
	journal, _ := diagnostics.New(2)
	for id := uint64(1); id <= 3; id++ {
		if err := journal.Record(diagnostics.Event{OperationID: id, Kind: "Search", Outcome: "Completed", WorkBytes: 10, Duration: time.Second}); err != nil {
			t.Fatal(err)
		}
	}
	events := journal.Snapshot()
	if len(events) != 2 || events[0].Sequence != 2 || events[1].Sequence != 3 {
		t.Fatalf("неограниченный или неверно упорядоченный журнал: %+v", events)
	}
	metrics := journal.Metrics()
	metric := metrics[diagnostics.MetricKey{Kind: "Search", Outcome: "Completed"}]
	if len(metrics) != 1 || metric.Operations != 3 || metric.Bytes != 30 {
		t.Fatalf("OperationID стал меткой или потерян объём: %+v", metrics)
	}
	if err := journal.Record(diagnostics.Event{OperationID: 1, Kind: "secret document text", Outcome: "Failed"}); err == nil {
		t.Fatal("недоверенный текст принят как метка")
	}
}

func TestPrivateCauseNeverAppearsInJSON(t *testing.T) {
	journal, _ := diagnostics.New(2)
	fault := app.Guard(1, app.Edit, func() error { panic("synthetic secret text") })
	fault = app.NewError(app.ResourceFailure, 1, app.Edit, errors.Join(errors.New("synthetic secret path"), fault))
	code, trace := diagnostics.FromError(fault)
	if code != "PanicFailure" || len(trace.Frames()) == 0 {
		t.Fatalf("потерян вложенный стек паники: %s", code)
	}
	if err := journal.Record(diagnostics.Event{OperationID: 1, Kind: "Edit", Outcome: "Failed", Code: code, Trace: trace}); err != nil {
		t.Fatal(err)
	}
	sink := &memorySink{}
	if err := journal.Flush(context.Background(), sink); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sink.Bytes(), []byte("secret")) || bytes.Contains(sink.Bytes(), []byte("/home/")) {
		t.Fatalf("диагностика раскрыла чувствительные данные: %s", sink.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(sink.Bytes()), &decoded); err != nil {
		t.Fatal(err)
	}
	before := sink.Len()
	if err := journal.Flush(context.Background(), sink); err != nil || sink.Len() != before {
		t.Fatal("повторный Flush продублировал подтверждённые события")
	}
}

func TestSinkFailurePreservesCauseWithoutExposingIt(t *testing.T) {
	journal, _ := diagnostics.New(2)
	if err := journal.Record(diagnostics.Event{OperationID: 1, Kind: "Save", Outcome: "Failed"}); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("synthetic secret path")
	err := journal.Flush(context.Background(), &memorySink{fault: cause})
	if !errors.Is(err, cause) || bytes.Contains([]byte(err.Error()), []byte("secret")) {
		t.Fatalf("небезопасная ошибка записи: %v", err)
	}
}

func TestCountersDoNotWrapAndProgressIsNotCountedTwice(t *testing.T) {
	journal, _ := diagnostics.New(4)
	for _, outcome := range []string{"Running", "Completed", "Completed"} {
		if err := journal.Record(diagnostics.Event{OperationID: 1, Kind: "Search", Outcome: outcome, WorkBytes: math.MaxUint64}); err != nil {
			t.Fatal(err)
		}
	}
	metrics := journal.Metrics()
	metric := metrics[diagnostics.MetricKey{Kind: "Search", Outcome: "Completed"}]
	if len(metrics) != 1 || metric.Operations != 2 || metric.Bytes != math.MaxUint64 || !metric.Overflowed {
		t.Fatalf("переполнение счётчика или двойной учёт progress: %+v", metrics)
	}
}
