package session

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// Manifest одного RecoveryGeneration связывает checkpoint catalogue и WAL Base.
// Session manifest хранит выбор активного поколения; это разные публикации.
type GenerationManifest struct {
	DocumentID        document.DocumentID
	Generation, WALID uint64
	Heads             GenerationHeads
	Extra             [16]byte
}

// encode проверяет поля и кодирует фиксированную UEGM schema 1 с SHA-256 хвостом.
func (m GenerationManifest) encode() ([256]byte, error) {
	var out [256]byte
	if m.DocumentID == 0 || m.Generation == 0 || m.WALID == 0 || !m.Heads.valid() {
		return out, document.ErrInvalid
	}
	copy(out[:4], "UEGM")
	binary.LittleEndian.PutUint16(out[4:6], 1)
	for i, value := range []uint64{uint64(m.DocumentID), m.Generation, m.WALID, m.Heads.Sequence, uint64(m.Heads.Revision)} {
		binary.LittleEndian.PutUint64(out[8+i*8:16+i*8], value)
	}
	for i, ref := range []document.PageRef{m.Heads.Root, m.Heads.History, m.Heads.Catalogue, m.Heads.SavedRoot} {
		putRef(out[48+i*40:88+i*40], ref)
	}
	copy(out[208:224], m.Extra[:])
	digest := sha256.Sum256(out[:224])
	copy(out[224:], digest[:])
	return out, nil
}

// ReadGenerationManifest читает backend под ctx, требуя ровно 256 байтов
// с известной схемой, корректным SHA-256 и ненулевыми ссылками. Возвращает
// GenerationManifest либо ошибку аргументов/I/O/схемы/повреждения; не выбирает
// активное поколение и не переписывает неизвестную схему.
func ReadGenerationManifest(ctx context.Context, backend document.PageBackend) (GenerationManifest, error) {
	var result GenerationManifest
	if ctx == nil || backend == nil {
		return result, document.ErrInvalid
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return result, err
	}
	if size != 256 {
		return result, ErrManifestCorrupt
	}
	var data [256]byte
	if err = readWALExact(ctx, backend, data[:], 0); err != nil {
		return result, err
	}
	if string(data[:4]) != "UEGM" || binary.LittleEndian.Uint16(data[4:6]) != 1 || binary.LittleEndian.Uint16(data[6:8]) != 0 {
		return result, ErrManifestSchema
	}
	digest := sha256.Sum256(data[:224])
	if !equalHash(digest, data[224:]) {
		return result, ErrManifestCorrupt
	}
	result = GenerationManifest{DocumentID: document.DocumentID(binary.LittleEndian.Uint64(data[8:16])), Generation: binary.LittleEndian.Uint64(data[16:24]), WALID: binary.LittleEndian.Uint64(data[24:32]), Heads: GenerationHeads{Sequence: binary.LittleEndian.Uint64(data[32:40]), Revision: document.Revision(binary.LittleEndian.Uint64(data[40:48])), Root: getRef(data[48:88]), History: getRef(data[88:128]), Catalogue: getRef(data[128:168]), SavedRoot: getRef(data[168:208])}}
	copy(result.Extra[:], data[208:224])
	if _, err = result.encode(); err != nil {
		return GenerationManifest{}, ErrManifestCorrupt
	}
	return result, nil
}

// writeGenerationManifest записывает только пустой draft, делает Sync и перечитывает точные байты.
func writeGenerationManifest(ctx context.Context, backend document.PageBackend, manifest GenerationManifest) ([32]byte, error) {
	var empty [32]byte
	bytes, err := manifest.encode()
	if err != nil {
		return empty, err
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return empty, err
	}
	if size != 0 {
		return empty, document.ErrInvalid
	}
	n, err := backend.WriteAt(ctx, bytes[:], 0)
	if err != nil {
		return empty, err
	}
	if n != len(bytes) {
		return empty, io.ErrShortWrite
	}
	if err = backend.Sync(ctx); err != nil {
		return empty, err
	}
	verified, err := ReadGenerationManifest(ctx, backend)
	if err != nil {
		return empty, err
	}
	if verified != manifest {
		return empty, ErrManifestCorrupt
	}
	return sha256.Sum256(bytes[:]), nil
}
