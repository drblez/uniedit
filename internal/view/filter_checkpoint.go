package view

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
	"io"
)

// FilterCheckpoint связывает полные source строки с durable draft и ≤8 КиБ bits.
// Он не публикует частичную visibility как Ready и не содержит исходного текста.
type FilterCheckpoint struct {
	// Schema=1, ChainSHA — точная семантика и исходная версия FilterChain.
	Schema   uint32
	ChainSHA [32]byte
	// Source хранит decoder/line/raw-prefix proof общего потокового reader.
	Source search.Checkpoint
	// Core адресует только Sync границы полных bitmap страниц.
	Core VisibilityDraftBoundary
	// WorkingCount/Visible/Bits — незаполненная последняя страница без ложного EOF.
	WorkingCount   uint32
	WorkingVisible uint64
	WorkingBits    []byte
	// LastEOL различает уже добавленную пустую EOF строку и её необходимость.
	LastEOL document.EOL
	// NextUTF8 — глобальная UTF-8 граница строки, не локальный offset mixed piece.
	NextUTF8 uint64
}

// validate проверяет closed schema, исходные координаты и bitmap до restore.
func (c FilterCheckpoint) validate() error {
	if c.Core.validate() != nil || c.Core.ExpectedTotal.Known || uint64(c.WorkingCount) > ^uint64(0)-c.Core.Lines || c.Source.Version.RootID != c.Core.Identity.RootID || c.Source.Version.Revision != c.Core.Identity.Revision || c.Source.ConfirmedRows == ^uint64(0) || c.Source.Lines.Line != c.Source.ConfirmedRows+1 || c.Schema != 1 || c.ChainSHA == ([32]byte{}) || c.Source.QuerySHA256 != c.ChainSHA || c.Source.StoreGeneration != c.Core.Identity.Generation || c.Source.CommittedStoreOffset != c.Core.DirectoryEnd || c.WorkingCount >= uint32(VisibilityPageLines) || c.Core.Partial || c.Source.ConfirmedRows != c.Core.Lines+uint64(c.WorkingCount) || c.LastEOL != "" && c.LastEOL != document.LF && c.LastEOL != document.CR && c.LastEOL != document.CRLF {
		return ErrFilterInvalid
	}
	if _, err := search.EncodeCheckpoint(c.Source); err != nil {
		return err
	}
	if c.WorkingCount == 0 {
		if len(c.WorkingBits) != 0 || c.WorkingVisible != 0 {
			return ErrFilterInvalid
		}
	} else {
		page := VisibilityPage{Count: c.WorkingCount, Kind: VisibilityBitmap, Bits: c.WorkingBits}
		count, err := pageVisible(page)
		if err != nil || count != c.WorkingVisible {
			return ErrFilterInvalid
		}
	}
	return nil
}

// EncodeFilterCheckpoint сериализует проверенный c в bounded UFL1 с SHA-256.
// Возвращает owned bytes/ошибку; caller делает Sync после data/directory barriers.
func EncodeFilterCheckpoint(c FilterCheckpoint) ([]byte, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(c)
	if err != nil || len(body) > (64<<10)-40 {
		return nil, ErrFilterInvalid
	}
	data := make([]byte, 40, len(body)+40)
	copy(data, "UFL1")
	binary.LittleEndian.PutUint32(data[4:], uint32(len(body)))
	digest := sha256.Sum256(body)
	copy(data[8:], digest[:])
	return append(data, body...), nil
}

// DecodeFilterCheckpoint принимает заимствованный data и проверяет schema/hash,
// неизвестные поля, координаты и padding. Возвращает owned checkpoint/ошибку;
// повреждение не разрешает обрезать/переписать уже подтверждённый draft.
func DecodeFilterCheckpoint(data []byte) (FilterCheckpoint, error) {
	if len(data) < 40 || len(data) > 64<<10 || string(data[:4]) != "UFL1" || int(binary.LittleEndian.Uint32(data[4:])) != len(data)-40 {
		return FilterCheckpoint{}, ErrFilterInvalid
	}
	digest := sha256.Sum256(data[40:])
	if !bytes.Equal(digest[:], data[8:40]) {
		return FilterCheckpoint{}, ErrFilterInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data[40:]))
	decoder.DisallowUnknownFields()
	var result FilterCheckpoint
	if err := decoder.Decode(&result); err != nil {
		return result, ErrFilterInvalid
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return result, ErrFilterInvalid
	}
	return result, result.validate()
}
