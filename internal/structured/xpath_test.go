package structured

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestXPathNamespaceAndClosedFunctions проверяет точные UTF-8 spans и отказ
// внешних/пользовательских функций без какой-либо возможности file/network I/O.
func TestXPathNamespaceAndClosedFunctions(t *testing.T) {
	text := `<r xmlns:p="urn:x"><p:a q="1">one</p:a><p:a q="2">two</p:a></r>`
	var got []XPathHit
	summary, err := RunXPath(t.Context(), []byte(text), XPathRequest{Expression: `//p:a[@q='2']`, Namespaces: map[string]string{"p": "urn:x"}}, treeAdmit, func(hit XPathHit) error { got = append(got, hit); return nil })
	if err != nil || summary.Count != 1 || len(got) != 1 || text[got[0].Start:got[0].End] != `<p:a q="2">two</p:a>` {
		t.Fatal(summary, got, err)
	}
	for _, expression := range []string{`document('file:///etc/passwd')`, `doc('http://example.invalid')`, `ext:run()`, `matches(., 'x')`, `//p:a[`, `$user`} {
		if _, err = RunXPath(t.Context(), []byte(text), XPathRequest{Expression: expression, Namespaces: map[string]string{"p": "urn:x"}}, treeAdmit, func(XPathHit) error { return nil }); err == nil {
			t.Fatal("accepted", expression)
		}
	}
	summary, err = RunXPath(t.Context(), []byte(text), XPathRequest{Expression: `count(//p:a)`, Namespaces: map[string]string{"p": "urn:x"}}, treeAdmit, func(XPathHit) error { return nil })
	if err != nil || summary.Scalar != "2" {
		t.Fatal(summary, err)
	}
	if _, err = RunXPath(t.Context(), []byte(strings.Repeat(" ", 100)+text), XPathRequest{Expression: "//*"}, func(_ context.Context, _ uint64) (func(), error) { return nil, ErrTreeResource }, func(XPathHit) error { return nil }); err == nil {
		t.Fatal("resource accepted")
	}
}

// TestXPathExpandedNamesAreExact проверяет namespace wildcards и отсутствие
// неявного default namespace у unprefixed XPath 1.0 name tests.
func TestXPathExpandedNamesAreExact(t *testing.T) {
	text := `<r xmlns="urn:d" xmlns:p="urn:x"><a/><p:a/><p:b/></r>`
	for _, trial := range []struct {
		expression string
		count      uint64
	}{
		{`//a`, 0}, {`//p:*`, 2}, {`//d:a`, 1}, {`name(/*)`, 0},
	} {
		summary, err := RunXPath(t.Context(), []byte(text), XPathRequest{Expression: trial.expression, Namespaces: map[string]string{"p": "urn:x", "d": "urn:d"}}, treeAdmit, func(XPathHit) error { return nil })
		if err != nil || summary.Count != trial.count {
			t.Fatal(trial, summary, err)
		}
		if trial.expression == `name(/*)` && summary.Scalar != "r" {
			t.Fatal(summary)
		}
	}
	if _, err := RunXPath(t.Context(), []byte(text), XPathRequest{Expression: `//missing:a`}, treeAdmit, func(XPathHit) error { return nil }); err == nil {
		t.Fatal("implicit prefix accepted")
	}
}

// FuzzXPathQueries проверяет malformed expressions на небольшом синтетическом XML.
// Размер одного fuzz образца ограничивает стоимость самого harness; production
// выражения допускаются ресурсным budget и worker watchdog, без этого cutoff.
func FuzzXPathQueries(f *testing.F) {
	for _, seed := range []string{"//*", "//p:a[@q='x']", "count(//*)", "//a[", "document('file:///x')", "//p:*", "name(/*)"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, expression string) {
		if len(expression) > 2048 {
			return
		}
		admit := func(context.Context, uint64) (func(), error) { return func() {}, nil }
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, _ = RunXPath(ctx, []byte(`<r xmlns:p="urn:x"><p:a q="x">one</p:a></r>`), XPathRequest{Expression: expression, Namespaces: map[string]string{"p": "urn:x"}}, admit, func(XPathHit) error { return nil })
	})
}
