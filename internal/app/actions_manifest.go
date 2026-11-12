package app

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"hash"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/session"
)

// editorManifestCheck сверяет один повторно прочитанный typed checkpoint и hash пути.
type editorManifestCheck struct {
	state    session.SessionDocument
	path     hash.Hash
	commits  uint64
	rejected bool
}

// BeginDocument проверяет отмену до чтения единственного элемента.
func (s *editorManifestCheck) BeginDocument(ctx context.Context, id uint64) error { return ctx.Err() }

// Field добавляет ограниченную порцию имени к hash без полной byte-копии пути.
func (s *editorManifestCheck) Field(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	if tag == session.SessionSourcePathField {
		_, _ = s.path.Write(data)
	}
	return ctx.Err()
}

// CommitDocument удерживает фиксированную metadata для сравнения с исходной.
func (s *editorManifestCheck) CommitDocument(ctx context.Context, state session.SessionDocument, _ session.BufferPreferences) error {
	s.state = state
	s.commits++
	return ctx.Err()
}

// RejectDocument запрещает признать damaged элемент успешным checkpoint.
func (s *editorManifestCheck) RejectDocument(ctx context.Context, id uint64, cause error) error {
	s.rejected = true
	return ctx.Err()
}

// writeEditorManifest публикует и повторно проверяет полный immutable manifest документа.
func writeEditorManifest(ctx context.Context, backend document.PageBackend, state session.SessionDocument, path string, readOnly bool, options ...desktopViewPreferences) error {
	data, err := session.EncodeSessionDocument(state)
	if err != nil {
		return err
	}
	prefs := session.BufferPreferences{TabWidth: 4, IndentWidth: 4, Highlight: true, ReadOnly: readOnly}
	if len(options) > 0 {
		prefs.WordWrap = options[0].WordWrap
	}
	preferences, err := session.EncodeBufferPreferences(prefs)
	if err != nil {
		return err
	}
	w, err := session.CreateManifest(ctx, backend, session.ManifestHeader{Generation: max(1, state.RecoveryGeneration)})
	if err != nil {
		return err
	}
	if err = w.BeginDocument(ctx, uint64(state.Document.ID)); err != nil {
		return err
	}
	if err = w.WriteFieldBytes(ctx, session.SessionStateField, data[:]); err != nil {
		return err
	}
	if state.Document.SourceID != 0 {
		for offset := 0; offset < len(path); {
			end := min(offset+448, len(path))
			if err = w.WriteFieldChunk(ctx, session.SessionSourcePathField, uint64(offset), []byte(path[offset:end]), end == len(path)); err != nil {
				return err
			}
			offset = end
		}
	}
	if err = w.WriteFieldBytes(ctx, session.SessionPreferencesField, preferences[:]); err != nil {
		return err
	}
	if len(options) > 0 {
		ui, encodeErr := options[0].encode()
		if encodeErr != nil {
			return encodeErr
		}
		if err = w.WriteFieldBytes(ctx, viewPreferencesField, ui[:]); err != nil {
			return err
		}
	}
	if err = w.CommitDocument(ctx); err != nil {
		return err
	}
	seal, err := w.Finish(ctx)
	if err != nil {
		return err
	}
	check := &editorManifestCheck{path: sha256.New()}
	result, err := session.ReadSession(ctx, backend, check, nil)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	for offset := 0; offset < len(path); {
		end := min(offset+448, len(path))
		_, _ = hasher.Write([]byte(path[offset:end]))
		offset = end
	}
	var expected [32]byte
	copy(expected[:], hasher.Sum(nil))
	var actual [32]byte
	copy(actual[:], check.path.Sum(nil))
	if !result.Complete || result.Seal != seal || check.commits != 1 || check.rejected || check.state != state || actual != expected {
		return session.ErrManifestCorrupt
	}
	return nil
}

// pendingSaveField хранит capability-имя журнала незавершённой публикации.
// Поле является совместимым расширением manifest, не путём пользовательского файла.
const pendingSaveField uint32 = 100

// rewriteEditorManifest переносит неизвестные поля/minor/Extra в новый checkpoint.
// Память ограничена порцией manifest; spool имеет отдельное одноразовое имя.
func rewriteEditorManifest(ctx context.Context, previous, destination, spool document.PageBackend, state session.SessionDocument, path string, readOnly, wordWrap bool, options desktopViewPreferences, pending platform.ObjectName) error {
	var data []byte
	if pending.ID != 0 {
		data = make([]byte, 16)
		binary.LittleEndian.PutUint64(data, pending.ID)
		binary.LittleEndian.PutUint64(data[8:], pending.Generation)
	}
	ui, err := options.encode()
	if err != nil {
		return err
	}
	_, err = session.RewriteSessionWithOptions(ctx, previous, destination, spool, 0, nil,
		func(ctx context.Context, old session.SessionDocument, prefs session.BufferPreferences) (session.SessionDocument, session.BufferPreferences, error) {
			prefs.ReadOnly = readOnly
			prefs.WordWrap = wordWrap
			return state, prefs, ctx.Err()
		}, session.SessionRewriteOptions{SourcePath: &path, Fields: map[uint32][]byte{pendingSaveField: data, viewPreferencesField: ui[:]}})
	return err
}
