// Package highlight описывает удаляемые стили исходного документа. Он не владеет
// текстом, dirty или историей и не может загрузить lexer/plugin из документа.
package highlight

import (
	"context"
	"crypto/sha256"
	"errors"
	"math"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

var (
	ErrInvalid  = errors.New("недопустимые метаданные подсветки")
	ErrStale    = errors.New("устаревшее поколение подсветки")
	ErrNotReady = errors.New("окончательные стили ещё не готовы")
	ErrTerminal = errors.New("поколение подсветки завершено; повтор требует нового поколения")
)

type LexKey struct {
	RootID                        document.RootID
	Revision                      document.Revision
	SourceVersion                 source.SourceVersion
	Language                      Language
	Lexer, Version                string
	PropertiesHash, WordListsHash [sha256.Size]byte
}

func (k LexKey) Validate() error {
	if k.RootID != 0 {
		if k.Revision == 0 || k.SourceVersion != (source.SourceVersion{}) {
			return ErrInvalid
		}
	} else if k.Revision != 0 || k.SourceVersion.Validate() != nil {
		return ErrInvalid
	}
	config, err := ConfigurationFor(k.Language)
	if err != nil {
		return err
	}
	properties, words := config.hashes()
	if k.Lexer != config.Lexer || k.Version != config.Version || k.PropertiesHash != properties || k.WordListsHash != words {
		return ErrInvalid
	}
	return nil
}
func RootKey(root document.RootID, revision document.Revision, language Language) (LexKey, error) {
	config, err := ConfigurationFor(language)
	if err != nil {
		return LexKey{}, err
	}
	properties, words := config.hashes()
	key := LexKey{RootID: root, Revision: revision, Language: language, Lexer: config.Lexer, Version: config.Version, PropertiesHash: properties, WordListsHash: words}
	return key, key.Validate()
}
func SourceKey(version source.SourceVersion, language Language) (LexKey, error) {
	config, err := ConfigurationFor(language)
	if err != nil {
		return LexKey{}, err
	}
	properties, words := config.hashes()
	key := LexKey{SourceVersion: version, Language: language, Lexer: config.Lexer, Version: config.Version, PropertiesHash: properties, WordListsHash: words}
	return key, key.Validate()
}

type GenerationState string

const (
	Draft    GenerationState = "Draft"
	Ready    GenerationState = "Ready"
	Disabled GenerationState = "Disabled"
)

type DisableReason string

const (
	MemoryPressure DisableReason = "MemoryPressure"
	SlowLexer      DisableReason = "SlowLexer"
	LexerFailure   DisableReason = "LexerFailure"
	Cancelled      DisableReason = "Cancelled"
	Unsupported    DisableReason = "Unsupported"
	StaleSource    DisableReason = "StaleSource"
	StorageFailure DisableReason = "StorageFailure"
)

func (r DisableReason) text() string {
	switch r {
	case MemoryPressure:
		return "недостаточно памяти"
	case SlowLexer:
		return "превышен бюджет времени"
	case LexerFailure:
		return "ошибка лексера"
	case Cancelled:
		return "операция отменена"
	case Unsupported:
		return "неподдерживаемая возможность лексера"
	case StaleSource:
		return "источник изменился"
	case StorageFailure:
		return "ошибка хранилища стилей"
	default:
		return ""
	}
}

// Каждый ref адресует дисковый paged artifact целиком; массива всех страниц RAM нет.
type ArtifactRef struct {
	ID, Generation, Bytes uint64
	SHA256                [sha256.Size]byte
}

func (r ArtifactRef) validate() error {
	if r.ID == 0 || r.Generation == 0 || r.Bytes > math.MaxInt64 || r.SHA256 == ([sha256.Size]byte{}) {
		return ErrInvalid
	}
	return nil
}

type Manifest struct {
	GenerationID                   uint64
	Key                            LexKey
	Length                         uint64
	Styles, LineStates, FoldLevels ArtifactRef
	FullPass, Folded               bool
}

func (m Manifest) validate() error {
	if m.GenerationID == 0 || m.Key.Validate() != nil || !m.FullPass || !m.Folded || m.Length > math.MaxInt64 {
		return ErrInvalid
	}
	for _, ref := range []ArtifactRef{m.Styles, m.LineStates, m.FoldLevels} {
		if ref.validate() != nil || ref.Generation != m.GenerationID {
			return ErrInvalid
		}
	}
	if m.Styles.Bytes != m.Length || m.LineStates.Bytes < 4 || m.LineStates.Bytes%4 != 0 || m.LineStates.Bytes != m.FoldLevels.Bytes || m.Styles.ID == m.LineStates.ID || m.Styles.ID == m.FoldLevels.ID || m.LineStates.ID == m.FoldLevels.ID {
		return ErrInvalid
	}
	return nil
}
func (m Manifest) Validate() error { return m.validate() }

type ArtifactVerifier interface {
	Verify(context.Context, ArtifactRef) error
}
type VerifiedManifest struct {
	manifest Manifest
	verified bool
}

func VerifyManifest(ctx context.Context, m Manifest, verifier ArtifactVerifier) (VerifiedManifest, error) {
	if ctx == nil || verifier == nil || m.validate() != nil {
		return VerifiedManifest{}, ErrInvalid
	}
	for _, ref := range []ArtifactRef{m.Styles, m.LineStates, m.FoldLevels} {
		if err := ctx.Err(); err != nil {
			return VerifiedManifest{}, err
		}
		if err := verifier.Verify(ctx, ref); err != nil {
			return VerifiedManifest{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return VerifiedManifest{}, err
	}
	return VerifiedManifest{manifest: m, verified: true}, nil
}

type StyleGeneration struct {
	ID                            uint64
	Key                           LexKey
	State                         GenerationState
	Pages, LineStates, FoldLevels ArtifactRef
	CommittedLength               uint64
	DisableReason                 DisableReason
}

func (s StyleGeneration) StatusText() string {
	switch s.State {
	case Draft:
		return "Подготовка подсветки"
	case Disabled:
		return "Подсветка отключена: " + s.DisableReason.text()
	default:
		return ""
	}
}

type Generation struct {
	mu    sync.Mutex
	state StyleGeneration
}

func NewGeneration(id uint64, key LexKey) (*Generation, error) {
	if id == 0 || key.Validate() != nil {
		return nil, ErrInvalid
	}
	return &Generation{state: StyleGeneration{ID: id, Key: key, State: Draft}}, nil
}
func (g *Generation) Snapshot() StyleGeneration { g.mu.Lock(); defer g.mu.Unlock(); return g.state }
func (g *Generation) ReadyFor(key LexKey) (StyleGeneration, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if key != g.state.Key {
		return StyleGeneration{}, ErrStale
	}
	if g.state.State != Ready {
		return StyleGeneration{}, ErrNotReady
	}
	return g.state, nil
}
func (g *Generation) Publish(verified VerifiedManifest) error {
	if !verified.verified {
		return ErrInvalid
	}
	m := verified.manifest
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state.State != Draft {
		return ErrTerminal
	}
	if m.GenerationID != g.state.ID || m.Key != g.state.Key {
		return ErrStale
	}
	g.state.Pages = m.Styles
	g.state.LineStates = m.LineStates
	g.state.FoldLevels = m.FoldLevels
	g.state.CommittedLength = m.Length
	g.state.State = Ready
	return nil
}
func (g *Generation) Disable(reason DisableReason) error {
	if reason.text() == "" {
		return ErrInvalid
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state.State == Disabled {
		return ErrTerminal
	}
	g.state.State = Disabled
	g.state.DisableReason = reason
	g.state.CommittedLength = 0
	g.state.Pages = ArtifactRef{}
	g.state.LineStates = ArtifactRef{}
	g.state.FoldLevels = ArtifactRef{}
	return nil
}
