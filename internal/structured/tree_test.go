package structured

import (
	"bytes"
	"context"
	"errors"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"strings"
	"testing"
)

// treeMemory — bounded синтетический backend теста ленивого cache.
type treeMemory struct{ data []byte }

func (b *treeMemory) Size(context.Context) (uint64, error) { return uint64(len(b.data)), nil }
func (b *treeMemory) ReadAt(_ context.Context, p []byte, o int64) (int, error) {
	return bytes.NewReader(b.data).ReadAt(p, o)
}
func (b *treeMemory) WriteAt(_ context.Context, p []byte, o int64) (int, error) {
	end := int(o) + len(p)
	if end > len(b.data) {
		b.data = append(b.data, make([]byte, end-len(b.data))...)
	}
	copy(b.data[int(o):], p)
	return len(p), nil
}
func (b *treeMemory) Sync(context.Context) error { return nil }

// treeAdmit допускает только небольшие синтетические данные данного теста.
func treeAdmit(context.Context, uint64) (func(), error) { return func() {}, nil }

// TestTreeJSONDuplicatePathsAndStale проверяет исходные spans и ordinal дублей,
// раскрытие только запрошенной страницы и отказ stale до navigation.
func TestTreeJSONDuplicatePathsAndStale(t *testing.T) {
	text := `{"a":1,"a":{"x":[true,null]},"z":"Ж"}`
	tree, err := BuildTree(t.Context(), &treeMemory{data: []byte(text)}, &treeMemory{}, TreeOptions{Format: "json", RootID: 3, Revision: 2, Admit: treeAdmit})
	if err != nil {
		t.Fatal(err)
	}
	page, err := tree.Children(t.Context(), tree.RootNode, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer page.Close()
	if page.Total != 3 || len(page.Nodes) != 2 || page.Nodes[0].Name != "a" || page.Nodes[1].Duplicate != 2 || page.Nodes[1].Parent != tree.RootNode {
		t.Fatal(page)
	}
	path, release, err := tree.Path(t.Context(), page.Nodes[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if path != `$["a"]#2` {
		t.Fatal(path)
	}
	found, err := tree.At(t.Context(), 12)
	if err != nil {
		t.Fatal(err)
	}
	defer found.Close()
	if found.Name != "a" || found.Kind != "object" {
		t.Fatal(found)
	}
	if !errors.Is(tree.Check(3, 3), ErrTreeStale) {
		t.Fatal("stale accepted")
	}
	span, err := tree.Resolve(t.Context(), page.Nodes[0].ID, 3, 2, func(_ context.Context, a, b uint64) (document.DocRange, error) {
		return document.DocRange{Start: document.DocPosition{RootID: 3, PieceID: 1, Offset: a}, End: document.DocPosition{RootID: 3, PieceID: 1, Offset: b}}, nil
	})
	if err != nil || text[span.Start.Offset:span.End.Offset] != "1" {
		t.Fatal(span, err)
	}
}

// TestTreeXMLNamespacesAndCancellation проверяет expanded имена и lazy cancel.
func TestTreeXMLNamespacesAndCancellation(t *testing.T) {
	text := `<r xmlns:p="urn:x"><p:a q="v"/><p:a>Ж</p:a></r>`
	tree, err := BuildTree(t.Context(), &treeMemory{data: []byte(text)}, &treeMemory{}, TreeOptions{Format: "xml", RootID: 4, Revision: 1, Admit: treeAdmit})
	if err != nil {
		t.Fatal(err)
	}
	root, err := tree.Children(t.Context(), tree.RootNode, 0, 128)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	page, err := tree.Children(t.Context(), root.Nodes[0].ID, 0, 128)
	if err != nil {
		t.Fatal(err)
	}
	defer page.Close()
	if len(page.Nodes) != 2 || page.Nodes[1].Namespace != "urn:x" || page.Nodes[1].Prefix != "p" || page.Nodes[1].Duplicate != 2 {
		t.Fatal(page.Nodes)
	}
	path, release, err := tree.Path(t.Context(), page.Nodes[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if path != "/Q{}r[1]/Q{urn%3Ax}a[2]" {
		t.Fatal(path)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = tree.Children(ctx, tree.RootNode, 0, 128); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestTreeAdmissionAndSnapshotChecksum подтверждает отказ до cache write и
// обнаружение даже корректной JSON подмены того же размера при новом owner.
func TestTreeAdmissionAndSnapshotChecksum(t *testing.T) {
	input := &treeMemory{data: []byte(`{"x":1}`)}
	cache := &treeMemory{}
	denied := func(context.Context, uint64) (func(), error) { return nil, ErrTreeResource }
	if _, err := BuildTree(t.Context(), input, cache, TreeOptions{Format: "json", RootID: 3, Revision: 1, Admit: denied}); !errors.Is(err, ErrTreeResource) || len(cache.data) != 0 {
		t.Fatal(err, len(cache.data))
	}
	tree, err := BuildTree(t.Context(), input, cache, TreeOptions{Format: "json", RootID: 3, Revision: 1, Admit: treeAdmit})
	if err != nil {
		t.Fatal(err)
	}
	tree.Detach()
	input.data = []byte(`{"x":2}`)
	if err = tree.Rebind(t.Context(), input, cache, treeAdmit, nil); !errors.Is(err, ErrTreeCorrupt) {
		t.Fatal(err)
	}
}

// TestTreePagesStayBounded хранит только раскрытые страницы даже при множестве
// siblings; абсолютный ordinal и duplicate occurrence сохраняются через страницы.
func TestTreePagesStayBounded(t *testing.T) {
	text := "{" + strings.Repeat(`"x":0,`, 9999) + `"x":0}`
	cache := &treeMemory{}
	tree, err := BuildTree(t.Context(), &treeMemory{data: []byte(text)}, cache, TreeOptions{Format: "json", RootID: 7, Revision: 1, Admit: treeAdmit})
	if err != nil {
		t.Fatal(err)
	}
	initial := len(cache.data)
	if initial > 4096 {
		t.Fatal(initial)
	}
	page, err := tree.Children(t.Context(), tree.RootNode, 9900, 128)
	if err != nil {
		t.Fatal(err)
	}
	defer page.Close()
	if page.Total != 10000 || len(page.Nodes) != 100 || page.Nodes[0].Ordinal != 9900 || page.Nodes[0].Duplicate != 9901 || len(cache.data)-initial > 128<<10 {
		t.Fatal(page.Total, len(page.Nodes), len(cache.data))
	}
}

// TestTreeXMLLogicalTextMatchesXPath связывает соседние CharData/CDATA в один
// logical text node с исходным span, сохраняя comment границу отдельных узлов.
func TestTreeXMLLogicalTextMatchesXPath(t *testing.T) {
	text := `<r>a<![CDATA[b]]>c<!--x-->d</r>`
	tree, err := BuildTree(t.Context(), &treeMemory{data: []byte(text)}, &treeMemory{}, TreeOptions{Format: "xml", RootID: 1, Revision: 1, Admit: treeAdmit})
	if err != nil {
		t.Fatal(err)
	}
	roots, err := tree.Children(t.Context(), tree.RootNode, 0, 128)
	if err != nil {
		t.Fatal(err)
	}
	defer roots.Close()
	page, err := tree.Children(t.Context(), roots.Nodes[0].ID, 0, 128)
	if err != nil {
		t.Fatal(err)
	}
	defer page.Close()
	if len(page.Nodes) != 3 || page.Nodes[0].Kind != "text" || page.Nodes[1].Kind != "comment" {
		t.Fatal(page.Nodes)
	}
	var hits []XPathHit
	_, err = RunXPath(t.Context(), []byte(text), XPathRequest{Expression: "//text()"}, treeAdmit, func(hit XPathHit) error { hits = append(hits, hit); return nil })
	if err != nil || len(hits) != 2 || hits[0].Start != page.Nodes[0].Start || hits[0].End != page.Nodes[0].End {
		t.Fatal(hits, page.Nodes, err)
	}
}
