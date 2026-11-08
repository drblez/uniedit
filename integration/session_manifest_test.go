//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/session"
)

type manifestProbe struct {
	current             uint64
	committed, rejected []uint64
	opaqueBytes         uint64
	writer              *session.ManifestWriter
}

func (p *manifestProbe) BeginDocument(ctx context.Context, id uint64) error {
	p.current = id
	if p.writer != nil {
		return p.writer.BeginDocument(ctx, id)
	}
	return nil
}
func (p *manifestProbe) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	if tag == 900 {
		p.opaqueBytes += uint64(len(data))
	}
	if p.writer != nil {
		return p.writer.WriteFieldChunk(ctx, tag, offset, data, last)
	}
	return nil
}
func (p *manifestProbe) CommitDocument(ctx context.Context, id uint64) error {
	p.committed = append(p.committed, id)
	p.current = 0
	if p.writer != nil {
		return p.writer.CommitDocument(ctx)
	}
	return nil
}
func (p *manifestProbe) RejectDocument(_ context.Context, id uint64, _ error) error {
	p.rejected = append(p.rejected, id)
	p.current = 0
	return nil
}

func TestSessionManifestStreamsUnknownCompatibleFieldsAndKeepsHeader(t *testing.T) {
	ctx := context.Background()
	file := newEditorPages(t)
	header := session.ManifestHeader{Generation: 7, Minor: 3}
	header.Extra[17] = 99
	writer, err := session.CreateManifest(ctx, file, header)
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.BeginDocument(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err = writer.WriteFieldBytes(ctx, 1, []byte("root-one")); err != nil {
		t.Fatal(err)
	}
	opaque := bytes.Repeat([]byte("future-compatible-data"), 50000)
	if err = writer.WriteFieldBytes(ctx, 900, opaque); err != nil {
		t.Fatal(err)
	}
	if err = writer.CommitDocument(ctx); err != nil {
		t.Fatal(err)
	}
	if err = writer.BeginDocument(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err = writer.WriteFieldBytes(ctx, 1, []byte("root-two")); err != nil {
		t.Fatal(err)
	}
	if err = writer.CommitDocument(ctx); err != nil {
		t.Fatal(err)
	}
	seal, err := writer.Finish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if seal.Documents != 2 {
		t.Fatal(seal)
	}
	other := newEditorPages(t)
	copyWriter, err := session.CreateManifest(ctx, other, header)
	if err != nil {
		t.Fatal(err)
	}
	copySink := &manifestProbe{writer: copyWriter}
	result, err := session.ReadManifest(ctx, file, copySink)
	if err != nil || result.Header != header || !result.Complete || copySink.opaqueBytes != uint64(len(opaque)) || len(copySink.committed) != 2 {
		t.Fatal(result, copySink, err)
	}
	copySeal, err := copyWriter.Finish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if copySeal != seal {
		t.Fatal("неизвестные поля потеряны", seal, copySeal)
	}
	left, err := os.ReadFile(file.file.Name())
	if err != nil {
		t.Fatal(err)
	}
	right, err := os.ReadFile(other.file.Name())
	if err != nil || sha256.Sum256(left) != sha256.Sum256(right) {
		t.Fatal("совместимый manifest изменён", err)
	}
}

func TestSessionManifestCorruptItemIsLocalizedAndUnknownMajorNeverWrites(t *testing.T) {
	ctx := context.Background()
	file := newEditorPages(t)
	writer, err := session.CreateManifest(ctx, file, session.ManifestHeader{Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	for id := uint64(1); id <= 2; id++ {
		if err = writer.BeginDocument(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err = writer.WriteFieldBytes(ctx, 1, []byte("descriptor")); err != nil {
			t.Fatal(err)
		}
		if err = writer.CommitDocument(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = writer.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	all, err := os.ReadFile(file.file.Name())
	if err != nil {
		t.Fatal(err)
	}
	all[96+512+32] ^= 1 // Поле первого документа; следующий Begin остаётся читаемым.
	if _, err = file.file.WriteAt(all, 0); err != nil {
		t.Fatal(err)
	}
	sink := &manifestProbe{}
	result, err := session.ReadManifest(ctx, file, sink)
	if !errors.Is(err, session.ErrManifestCorrupt) || len(sink.rejected) != 1 || sink.rejected[0] != 1 || len(sink.committed) != 1 || sink.committed[0] != 2 || result.Complete {
		t.Fatal(result, sink, err)
	}
	all[4] = 2
	if _, err = file.file.WriteAt(all, 0); err != nil {
		t.Fatal(err)
	}
	before := sha256.Sum256(all)
	_, err = session.ReadManifest(ctx, file, &manifestProbe{})
	if !errors.Is(err, session.ErrManifestSchema) {
		t.Fatal(err)
	}
	after, err := os.ReadFile(file.file.Name())
	if err != nil || sha256.Sum256(after) != before {
		t.Fatal("unknown schema переписана", err)
	}
}
