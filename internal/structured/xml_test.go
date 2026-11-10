package structured

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// TestXMLNamespacesAndRanges проверяет expanded names и точные исходные spans.
func TestXMLNamespacesAndRanges(t *testing.T) {
	input := `<r xmlns="urn:r" xmlns:n="urn:n"><n:x a="v&amp;z" n:a="other">text<![CDATA[tail]]></n:x></r>`
	var events []XMLEvent
	err := ValidateXML(t.Context(), strings.NewReader(input), XMLOptions{Admit: freeAdmission, Visit: func(e XMLEvent) error { events = append(events, e); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	var elements, attrs int
	for _, e := range events {
		if e.Start.Offset > e.End.Offset || e.End.Offset > uint64(len(input)) {
			t.Fatal(e)
		}
		if e.Kind == "element" {
			elements++
			if e.Local == "x" && e.Namespace != "urn:n" {
				t.Fatal(e)
			}
			if e.Local == "r" && e.Namespace != "urn:r" {
				t.Fatal(e)
			}
		}
		if e.Kind == "attribute" {
			attrs++
			if e.Prefix == "" && e.Namespace != "" {
				t.Fatal("default namespace applied to attr", e)
			}
		}
	}
	if elements != 2 || attrs != 2 {
		t.Fatal(events)
	}
}

// TestXMLRejectsNamespaceAndExternalInput запрещает DTD/XXE без внешнего I/O.
func TestXMLRejectsNamespaceAndExternalInput(t *testing.T) {
	for _, input := range []string{`<p:r/>`, `<r p:a="1"/>`, `<r xmlns:p=""/>`, `<r xmlns:xml="bad"/>`, `<r xmlns:xmlns="u"/>`, `<r xmlns="http://www.w3.org/2000/xmlns/"/>`, `<r a="1" a="2"/>`, `<r xmlns:a="u" xmlns:b="u" a:x="1" b:x="2"/>`, `<r></x>`, `<r/><x/>`, `text<r/>`, `<r>&unknown;</r>`, `<!DOCTYPE r SYSTEM "file:///uniedit-synthetic-private"><r/>`, `<!DOCTYPE r [<!ENTITY x SYSTEM "https://invalid.example/entity">]><r>&x;</r>`, `<r><a:b:c/></r>`, `<r xmlns:p="u"><p:x/></r><p:x/>`} {
		if err := ValidateXML(t.Context(), strings.NewReader(input), XMLOptions{Admit: freeAdmission}); err == nil {
			t.Fatal("accepted", input)
		}
	}
}

// TestXMLSafeFormatAndRefusal сохраняет CharData/CDATA/PI/comments/префиксы.
func TestXMLSafeFormatAndRefusal(t *testing.T) {
	input := `<?xml version="1.0"?><r  xmlns:n = "urn:n" a = 'x&amp;y'><n:x><![CDATA[x < y]]></n:x><!-- keep --><?pi keep?></r>`
	var out bytes.Buffer
	if err := FormatXML(t.Context(), strings.NewReader(input), &out, XMLOptions{Admit: freeAdmission}); err != nil {
		t.Fatal(err)
	}
	want := "<?xml version=\"1.0\"?>\n<r xmlns:n=\"urn:n\" a='x&amp;y'><n:x><![CDATA[x < y]]></n:x><!-- keep --><?pi keep?></r>\n"
	if out.String() != want {
		t.Fatalf("%q", out.String())
	}
	for _, input := range []string{`<r>hello<b/>tail</r>`, `<r xml:space="preserve"> x <b/> y </r>`} {
		out.Reset()
		if !errors.Is(FormatXML(t.Context(), strings.NewReader(input), &out, XMLOptions{Admit: freeAdmission}), ErrUnsafeXMLFormatting) {
			t.Fatal("unsafe formatter", input)
		}
	}
}

// TestXMLPhysicalErrorsQueriesAndResources проверяет позиции/поиск/отмену/admission.
func TestXMLPhysicalErrorsQueriesAndResources(t *testing.T) {
	var hits []XMLEvent
	opts := XMLOptions{Admit: freeAdmission, Query: &XMLQuery{Pattern: "x&y", Attributes: true}, Visit: func(e XMLEvent) error {
		if e.Match {
			hits = append(hits, e)
		}
		return nil
	}}
	if err := ValidateXML(t.Context(), strings.NewReader("\n\n<r a=\"x&amp;y\">x&amp;y</r>"), opts); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Kind != "attribute" || hits[0].Start.Line != 3 {
		t.Fatal(hits)
	}
	err := ValidateXML(t.Context(), strings.NewReader("\n\n<r><x></r>"), XMLOptions{Admit: freeAdmission})
	var syntax *SyntaxError
	if !errors.As(err, &syntax) || syntax.Position.Line != 3 {
		t.Fatal(err)
	}
	denied := errors.New("denied")
	if !errors.Is(ValidateXML(t.Context(), strings.NewReader(`<r/>`), XMLOptions{Admit: func(context.Context, uint64) (func(), error) { return nil, denied }}), denied) {
		t.Fatal("resource")
	}
	if !errors.Is(ValidateXML(t.Context(), io.MultiReader(strings.NewReader(`<r a="`), jsonCancelReader{}), XMLOptions{Admit: freeAdmission}), context.Canceled) {
		t.Fatal("cancel")
	}
}

// TestXMLLargeTokenAdmission допускает большой токен до аллокации encoding/xml.
func TestXMLLargeTokenAdmission(t *testing.T) {
	var current, peak uint64
	opts := XMLOptions{Admit: func(ctx context.Context, n uint64) (func(), error) {
		current += n
		peak = max(peak, current)
		return func() { current -= n }, ctx.Err()
	}}
	input := io.MultiReader(strings.NewReader(`<r a="`), io.LimitReader(zeroJSONReader{}, 2<<20), strings.NewReader(`"/>`))
	if err := ValidateXML(t.Context(), input, opts); err != nil {
		t.Fatal(err)
	}
	if current != 0 || peak < 2<<20 {
		t.Fatal("unaccounted token", peak, current)
	}
}

// TestXMLTextAcrossCDATA проверяет decoded поиск без потери физического диапазона.
func TestXMLTextAcrossCDATA(t *testing.T) {
	input := `<r>text<![CDATA[tail]]>suffix<x/>texttail</r>`
	var hits []XMLEvent
	opts := XMLOptions{Admit: freeAdmission, Query: &XMLQuery{Pattern: "texttail", Text: true}, Visit: func(e XMLEvent) error {
		if e.Match {
			hits = append(hits, e)
		}
		return nil
	}}
	if err := ValidateXML(t.Context(), strings.NewReader(input), opts); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].Start.Offset != 3 || hits[0].End.Offset <= hits[0].Start.Offset {
		t.Fatal(hits)
	}
}

// TestXMLScopeAndMalformedProlog проверяет shadowing, default reset и XML S.
func TestXMLScopeAndMalformedProlog(t *testing.T) {
	for _, input := range []string{`<r xmlns="u"><x xmlns=""><n:y xmlns:n="v"/></x></r>`, `<r xml:lang="ru"/>`, `<r xmlns:xml="http://www.w3.org/XML/1998/namespace"/>`} {
		if err := ValidateXML(t.Context(), strings.NewReader(input), XMLOptions{Admit: freeAdmission}); err != nil {
			t.Fatal(input, err)
		}
	}
	for _, input := range []string{`&#32;<r/>`, `<![CDATA[ ]]><r/>`, `<r/><![CDATA[ ]]>`, `<a:1x xmlns:a="u"/>`, `<1x/>`, `<?XML version="1.0"?><r/>`, ` <r/><?xml version="1.0"?>`} {
		if err := ValidateXML(t.Context(), strings.NewReader(input), XMLOptions{Admit: freeAdmission}); err == nil {
			t.Fatal("accepted", input)
		}
	}
}

// TestXMLLargeTokenCancellation гарантирует прогресс/отмену внутри RawToken.
func TestXMLLargeTokenCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var observed bool
	opts := XMLOptions{Admit: freeAdmission, Progress: func(p Position) error {
		if p.Offset >= 64<<10 {
			observed = true
			cancel()
		}
		return ctx.Err()
	}}
	input := io.MultiReader(strings.NewReader(`<r>`), io.LimitReader(zeroJSONReader{}, 1<<20), strings.NewReader(`</r>`))
	if err := ValidateXML(ctx, input, opts); !errors.Is(err, context.Canceled) || !observed {
		t.Fatal(err, observed)
	}
}

// FuzzXMLValidation проверяет устойчивость токенов, namespaces и resource cleanup.
func FuzzXMLValidation(f *testing.F) {
	for _, s := range []string{`<r/>`, `<r xmlns:n="u"><n:x/></r>`, `<!DOCTYPE r><r/>`, `<r>text<![CDATA[tail]]></r>`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_ = ValidateXML(t.Context(), strings.NewReader(s), XMLOptions{Admit: freeAdmission})
	})
}
