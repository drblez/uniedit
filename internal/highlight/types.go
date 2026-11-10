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
	// ErrInvalid — недопустимые метаданные подсветки.
	ErrInvalid = errors.New("недопустимые метаданные подсветки")
	// ErrStale — устаревшее поколение подсветки.
	ErrStale = errors.New("устаревшее поколение подсветки")
	// ErrNotReady — окончательные стили ещё не готовы.
	ErrNotReady = errors.New("окончательные стили ещё не готовы")
	// ErrTerminal — поколение подсветки завершено; повтор требует нового поколения.
	ErrTerminal = errors.New("поколение подсветки завершено; повтор требует нового поколения")
)

// LexKey связывает либо RootID/Revision, либо SourceVersion, с Language,
// Lexer/Version и PropertiesHash/WordListsHash закрытой конфигурации.
// Theme/viewport не меняют идентичность baseline; пользовательский текст
// не используется как путь исполняемого lexer/plugin.
type LexKey struct {
	RootID                        document.RootID
	Revision                      document.Revision
	SourceVersion                 source.SourceVersion
	Language                      Language
	Lexer, Version                string
	PropertiesHash, WordListsHash [sha256.Size]byte
}

// Validate проверяет k: ровно root/revision либо source-version, поддержанный
// Language и точные Lexer/Version/hash закрытых properties/wordlists.
// Возвращает ErrInvalid/ошибку конфигурации либо nil; тему и native окно в key
// не включает, поэтому один baseline переиспользуется между Full/Windowed.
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

// RootKey принимает ненулевые root/revision и language и возвращает frozen
// LexKey с compile-time конфигурацией либо ошибку проверки. Пользовательские
// свойства/plugin paths не принимает, source-version в root key остаётся нулевой.
func RootKey(root document.RootID, revision document.Revision, language Language) (LexKey, error) {
	config, err := ConfigurationFor(language)
	if err != nil {
		return LexKey{}, err
	}
	properties, words := config.hashes()
	key := LexKey{RootID: root, Revision: revision, Language: language, Lexer: config.Lexer, Version: config.Version, PropertiesHash: properties, WordListsHash: words}
	return key, key.Validate()
}

// SourceKey принимает checked version и language, возвращает LexKey исходника
// с whitelist hashes либо ошибку. RootID/Revision нулевые; последующий reader
// обязан подтвердить ту же физическую source-version до публикации стилей.
func SourceKey(version source.SourceVersion, language Language) (LexKey, error) {
	config, err := ConfigurationFor(language)
	if err != nil {
		return LexKey{}, err
	}
	properties, words := config.hashes()
	key := LexKey{SourceVersion: version, Language: language, Lexer: config.Lexer, Version: config.Version, PropertiesHash: properties, WordListsHash: words}
	return key, key.Validate()
}

// GenerationState отражает Draft подготовку, Ready проверенный полный pass
// либо Disabled отказ без права автоматического повтора при scroll.
type GenerationState string

// Draft не публикует окончательные стили; Ready требует verified manifest;
// Disabled сохраняет текст и явную причину без повторного фонового цикла.
const (
	Draft    GenerationState = "Draft"
	Ready    GenerationState = "Ready"
	Disabled GenerationState = "Disabled"
)

// DisableReason — закрытая безопасная причина отключения, не текст исключения.
type DisableReason string

// MemoryPressure — RAM, SlowLexer — deadline, LexerFailure — lexer отказ,
// Cancelled — отмена, Unsupported — возможность, StaleSource — другая версия,
// StorageFailure — артефакт/I/O. Все причины отображаются фиксированным текстом.
const (
	MemoryPressure DisableReason = "MemoryPressure"
	SlowLexer      DisableReason = "SlowLexer"
	LexerFailure   DisableReason = "LexerFailure"
	Cancelled      DisableReason = "Cancelled"
	Unsupported    DisableReason = "Unsupported"
	StaleSource    DisableReason = "StaleSource"
	StorageFailure DisableReason = "StorageFailure"
)

// text отображает закрытую причину отключения в безопасный русский статус, неизвестная даёт пусто.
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

// validate проверяет ненулевые ID/generation/SHA-256 и byte length≤MaxInt64 артефакта.
func (r ArtifactRef) validate() error {
	if r.ID == 0 || r.Generation == 0 || r.Bytes > math.MaxInt64 || r.SHA256 == ([sha256.Size]byte{}) {
		return ErrInvalid
	}
	return nil
}

// Manifest связывает ненулевую GenerationID, Key и source Length bytes с
// независимыми Styles/LineStates/FoldLevels ArtifactRef той же generation.
// FullPass/Folded обязательны для Ready; syntax validation не заменяет
// полный hash/I/O verify и подтверждение текущей source/root версии.
type Manifest struct {
	GenerationID                   uint64
	Key                            LexKey
	Length                         uint64
	Styles, LineStates, FoldLevels ArtifactRef
	FullPass, Folded               bool
}

// validate проверяет full Lex/Fold, точный key/generation, независимые artifacts
// и согласованные размеры styles/states/folds, без чтения самих файлов.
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

// Validate проверяет schema/invariants m и возвращает ErrInvalid либо nil.
// Полную сохранность bytes/hash и ту же source-version подтверждает VerifyManifest
// и owner; одна синтаксическая проверка не даёт права Publish Ready.
func (m Manifest) Validate() error { return m.validate() }

// ArtifactVerifier под ctx проверяет один ArtifactRef целиком: length/hash/
// generation и доступность immutable bytes; Verify возвращает ошибку либо nil.
// Контроллер не получает os.File и не выполняет синхронный disk I/O на GUI.
type ArtifactVerifier interface {
	Verify(context.Context, ArtifactRef) error
}

// VerifiedManifest — capability проверенного manifest; private verified
// может выставить лишь VerifyManifest после всех artifact/ctx проверок.
type VerifiedManifest struct {
	manifest Manifest
	verified bool
}

// VerifyManifest принимает ctx, checked m и обязательный verifier artifacts.
// Возвращает VerifiedManifest лишь после проверки всех трёх файлов и контекста
// либо ошибку схемы/версии/I/O/hash/отмены. Файлы не меняет, source ownership
// и Sync caller подтверждает до вызова; публично подделать verified flag нельзя.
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

// StyleGeneration — копия ID/Key/State, derived Pages/LineStates/FoldLevels,
// CommittedLength полного проверенного префикса и DisableReason при Disabled.
// Не содержит текста, Root ownership, dirty-флага или истории документа.
type StyleGeneration struct {
	ID                            uint64
	Key                           LexKey
	State                         GenerationState
	Pages, LineStates, FoldLevels ArtifactRef
	CommittedLength               uint64
	DisableReason                 DisableReason
}

// StatusText возвращает фиксированный русский статус подготовки/отключения
// по State/DisableReason либо пустую строку Ready/неизвестного состояния.
// Не включает исходный текст лексера, пути и содержимое документа.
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

// Generation под mu хранит state одного derived поколения, не изменяя Document.
type Generation struct {
	mu    sync.Mutex
	state StyleGeneration
}

// NewGeneration принимает ненулевой id и проверенный key, возвращает Draft
// Generation либо ErrInvalid. Не запускает lexer/I/O и не получает ownership
// текста; caller отдельно выполняет pass, Sync и VerifyManifest.
func NewGeneration(id uint64, key LexKey) (*Generation, error) {
	if id == 0 || key.Validate() != nil {
		return nil, ErrInvalid
	}
	return &Generation{state: StyleGeneration{ID: id, Key: key, State: Draft}}, nil
}

// Snapshot возвращает согласованную копию StyleGeneration под mutex.
// Копия не содержит полный массив styles и не меняет root/dirty/history.
func (g *Generation) Snapshot() StyleGeneration { g.mu.Lock(); defer g.mu.Unlock(); return g.state }

// ReadyFor принимает точный key запрошенного snapshot и возвращает Ready
// metadata либо ErrStale/ErrNotReady. Другой key не подменяется ближайшей
// версией; физическую доступность artifacts обеспечивает owner.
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

// Publish принимает capability verified, полученную VerifyManifest.
// Возвращает ErrInvalid/ErrTerminal/ErrStale либо nil атомарной публикации
// Ready полного прохода. Не выполняет I/O и не меняет Document/историю;
// частичные/непроверенные artifacts не публикуются как успешный baseline.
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

// Disable принимает закрытую reason и переводит поколение в Disabled,
// сбрасывая derived refs/CommittedLength без изменения текста/dirty/history.
// Возвращает ErrInvalid для неизвестной причины, ErrTerminal при повторе
// либо nil. Новый проход требует явного нового generation, не scroll retry.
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
