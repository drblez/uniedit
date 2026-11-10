//go:build integration

package integration_test

import (
	"encoding/binary"
	"encoding/json"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/structured"
	"git.drblez.ru/drblez/uniedit/internal/worker"
	"strings"
	"testing"
	"time"
)

// TestRemoteXPathNamespaceDiskOutput подтверждает реальный ограниченный worker,
// namespaces, полные disk records, scalar, отсутствие успешного усечения/XXE.
func TestRemoteXPathNamespaceDiskOutput(t *testing.T) {
	f := newRemoteMatchFixture(t)
	d, err := f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := d.OpenObject(f.ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 3, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	text := `<r xmlns:p="urn:x"><p:a q="1">one</p:a><p:a q="2">two</p:a></r>`
	writeRemoteMatchText(t, f.ctx, f.line, text)
	for _, trial := range []struct {
		expression, kind, scalar string
		count                    uint64
	}{
		{`//p:a[@q='2']`, "nodes", "", 1}, {`count(//p:a)`, "number", "2", 0}, {`//p:a/@q`, "nodes", "", 2},
	} {
		if err = f.pattern.Shrink(f.ctx, 0); err != nil {
			t.Fatal(err)
		}
		if err = output.Shrink(f.ctx, 0); err != nil {
			t.Fatal(err)
		}
		request, _ := json.Marshal(structured.XPathRequest{Expression: trial.expression, Namespaces: map[string]string{"p": "urn:x"}})
		writeRemoteMatchText(t, f.ctx, f.pattern, string(request))
		reply, err := worker.RunRemoteXPath(f.ctx, f.line, f.pattern, output, 8<<20, time.Second, nil)
		if err != nil {
			t.Fatal(err)
		}
		var summary struct {
			structured.XPathSummary
			ScalarBytes uint64
		}
		if err = json.Unmarshal(reply.Frame.Payload, &summary); err != nil || summary.Kind != trial.kind || summary.Count != trial.count {
			t.Fatal(string(reply.Frame.Payload), err)
		}
		data := make([]byte, 128)
		n, err := output.ReadAt(f.ctx, data, 0)
		data = data[:n]
		if trial.kind == "number" {
			if string(data) != trial.scalar {
				t.Fatal(string(data))
			}
		} else {
			if uint64(len(data)) != 24*trial.count {
				t.Fatal(len(data), err)
			}
			start, end := binary.LittleEndian.Uint64(data), binary.LittleEndian.Uint64(data[8:])
			if trial.count == 1 && text[start:end] != `<p:a q="2">two</p:a>` {
				t.Fatal(start, end, text[start:end])
			}
		}
	}
	if err = f.pattern.Shrink(f.ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err = output.Shrink(f.ctx, 0); err != nil {
		t.Fatal(err)
	}
	request, _ := json.Marshal(structured.XPathRequest{Expression: `document('file:///etc/passwd')`})
	writeRemoteMatchText(t, f.ctx, f.pattern, string(request))
	if _, err = worker.RunRemoteXPath(f.ctx, f.line, f.pattern, output, 8<<20, time.Second, nil); err == nil {
		t.Fatal("external function accepted")
	}
	size, e := output.Size(f.ctx)
	if e != nil || size != 0 {
		t.Fatal("invalid query published", size, e)
	}
}

// TestRemoteXPathNoResultCutoff записывает >128 узлов через несколько compute permits.
func TestRemoteXPathNoResultCutoff(t *testing.T) {
	f := newRemoteMatchFixture(t)
	d, err := f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := d.OpenObject(f.ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 3, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	text := "<r>" + strings.Repeat("<a/>", 10000) + "</r>"
	writeRemoteMatchText(t, f.ctx, f.line, text)
	writeRemoteMatchText(t, f.ctx, f.pattern, `{"expression":"//a","namespaces":{}}`)
	reply, err := worker.RunRemoteXPath(f.ctx, f.line, f.pattern, output, 64<<20, 2*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	var summary structured.XPathSummary
	if json.Unmarshal(reply.Frame.Payload, &summary) != nil || summary.Count != 10000 {
		t.Fatal(string(reply.Frame.Payload))
	}
	size, err := output.Size(f.ctx)
	if err != nil || size != 240000 {
		t.Fatal(size, err)
	}
}

// TestRemoteXPathDeniedCreditAndDeadline не выдаёт draft за успешную выборку;
// watchdog не оставляет работающий вне контроля запрос после terminal failure.
func TestRemoteXPathDeniedCreditAndDeadline(t *testing.T) {
	f := newRemoteMatchFixture(t)
	d, err := f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := d.OpenObject(f.ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 3, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	writeRemoteMatchText(t, f.ctx, f.line, "<r>"+strings.Repeat("<a/>", 10000)+"</r>")
	writeRemoteMatchText(t, f.ctx, f.pattern, `{"expression":"//*","namespaces":{}}`)
	if _, err = worker.RunRemoteXPath(f.ctx, f.line, f.pattern, output, 1, time.Second, nil); err == nil {
		t.Fatal("credit denial accepted")
	}
	size, err := output.Size(f.ctx)
	if err != nil || size != 0 {
		t.Fatal("published denied output", size, err)
	}
	started := time.Now()
	if _, err = worker.RunRemoteXPath(f.ctx, f.line, f.pattern, output, 64<<20, time.Nanosecond, nil); err == nil {
		t.Fatal("deadline accepted")
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("unbounded XPath deadline")
	}
}

// TestRemoteXPathLongQueryAndScalar использует UTF-8 query >256 КиБ через file
// reference; полный scalar сохраняется на диске без transport/product cutoff.
func TestRemoteXPathLongQueryAndScalar(t *testing.T) {
	f := newRemoteMatchFixture(t)
	d, err := f.pool.OpenRootForRole(f.ctx, worker.BulkRole, f.state, []worker.ResourceKey{{Generation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := d.OpenObject(f.ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 3, Generation: 1}, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	writeRemoteMatchText(t, f.ctx, f.line, "<r/>")
	value := strings.Repeat("x", 300000)
	request, _ := json.Marshal(structured.XPathRequest{Expression: "'" + value + "'"})
	writeRemoteMatchText(t, f.ctx, f.pattern, string(request))
	reply, err := worker.RunRemoteXPath(f.ctx, f.line, f.pattern, output, 512<<20, 2*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	var summary struct {
		structured.XPathSummary
		ScalarBytes uint64
	}
	if json.Unmarshal(reply.Frame.Payload, &summary) != nil || summary.Kind != "string" || summary.ScalarBytes != 300000 {
		t.Fatal(string(reply.Frame.Payload))
	}
	buffer := make([]byte, 64<<10)
	for offset := uint64(0); offset < 300000; {
		count := min(uint64(len(buffer)), 300000-offset)
		n, err := output.ReadAt(f.ctx, buffer[:count], int64(offset))
		if err != nil || uint64(n) != count || string(buffer[:count]) != value[offset:offset+count] {
			t.Fatal("scalar bytes", offset, n, err)
		}
		offset += count
	}
}
