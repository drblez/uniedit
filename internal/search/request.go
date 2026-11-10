package search

import (
	"context"
	"errors"
	"path/filepath"
	"time"
	"unicode/utf8"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// ErrResource означает отказ до небезопасной аллокации; он не завершает поиск успешно.
var ErrResource = errors.New("недостаточно ресурса для сопоставления")

// Scope определяет владельца искомой версии: снимок буфера либо файлы на диске.
type Scope string

const (
	// CurrentScope ищет в снимке текущего документа, включая несохранённые правки.
	CurrentScope Scope = "Current"
	// OpenedScope ищет в зафиксированных снимках всех открытых документов.
	OpenedScope Scope = "Opened"
	// DirectoryScope ищет дисковые файлы, не подменяя их открытыми буферами.
	DirectoryScope Scope = "Directory"
)

// SearchVersion закрепляет единственный источник результата; неизвестные координаты
// строки и UTF-8 не требуются для создания снимка.
type SearchVersion struct {
	// DocumentID, RootID и Revision адресуют immutable снимок открытого документа.
	DocumentID document.DocumentID
	RootID     document.RootID
	Revision   document.Revision
	// Source задаёт версию диска; для автономного несохранённого документа равен nil.
	Source *source.SourceVersion
}

// SearchRequest задаёт область и семантику полного поиска. У запроса нет ограничения
// числа строк, совпадений или длительности всей операции.
type SearchRequest struct {
	// ID — ненулевой идентификатор запуска; повтор получает новый ID.
	ID uint64
	// Pattern — корректный UTF-8 образец Go regexp либо непустой буквальный текст.
	Pattern string
	// Regexp включает синтаксис regexp; иначе используется потоковый буквальный поиск.
	Regexp bool
	// CaseSensitive отключает Unicode SimpleFold при точном сравнении.
	CaseSensitive bool
	// WholeWord требует Unicode L/N/M/_ границы вокруг всего совпадения.
	WholeWord bool
	// Scope различает текущий/открытые буферы и дисковый каталог.
	Scope Scope
	// Versions содержит закреплённые версии открытых документов; каталог планируется отдельно.
	Versions []SearchVersion
	// Directory — путь области дискового поиска, не выводимый в диагностике.
	Directory string
	// Recursive разрешает обход вложенных каталогов; ссылки не обходятся.
	Recursive bool
	// DirectoryFormat задаёт явный strict codec дискового поиска; nil использует
	// BOM/UTF-8. Выбор включён в query hash и не меняется во время resume.
	DirectoryFormat *document.Format `json:",omitempty"`
	// RegexpCallBudget ограничивает один непрерываемый вызов; ноль означает 30 секунд.
	RegexpCallBudget time.Duration
}

// CallBudget возвращает бюджет одного regexp вызова с учётом значения по умолчанию.
// Получатель не меняется; ноль даёт 30 секунд, отрицательное значение отвергает Validate.
func (r SearchRequest) CallBudget() time.Duration {
	if r.RegexpCallBudget == 0 {
		return 30 * time.Second
	}
	return r.RegexpCallBudget
}

// Admission резервирует bytes дополнительной памяти до аллокации. Возвращаемый
// release освобождает резерв ровно один раз; при ошибке резерв не должен создаваться.
type Admission func(ctx context.Context, bytes uint64) (release func(), err error)

// ComputeGate исполняет regexp внутри изолированного worker. RunRegexp получает
// ctx и синхронный action без файлового I/O, возвращает его ошибку/отмену.
// Реальный WireGate запрашивает разрешение parent watchdog до входа в action.
type ComputeGate interface {
	RunRegexp(context.Context, func() error) error
}

// Validate проверяет request до обхода/запуска. Возвращает ErrInvalid при неверных
// ID, области, версии, UTF-8 или бюджете; отсутствие полного индекса допустимо.
func (r SearchRequest) Validate() error {
	if r.ID == 0 || !utf8.ValidString(r.Pattern) || !r.Regexp && r.Pattern == "" || r.RegexpCallBudget < 0 {
		return ErrInvalid
	}
	switch r.Scope {
	case CurrentScope, OpenedScope:
		if r.Directory != "" || r.Recursive || r.DirectoryFormat != nil || len(r.Versions) == 0 || r.Scope == CurrentScope && len(r.Versions) != 1 {
			return ErrInvalid
		}
		for _, version := range r.Versions {
			if version.DocumentID == 0 || version.RootID == 0 || version.Revision == 0 || version.Source != nil && version.Source.Validate() != nil {
				return ErrInvalid
			}
		}
	case DirectoryScope:
		if !filepath.IsAbs(r.Directory) || len(r.Versions) != 0 || r.DirectoryFormat != nil && r.DirectoryFormat.Validate() != nil {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	return nil
}

// Snapshot возвращает собственную копию request и массива версий после Validate.
// Источники копируются по значению, чтобы изменение списка вкладок не изменило
// область уже начатого поиска. Вызывающий удерживает соответствующие immutable roots.
func (r SearchRequest) Snapshot() (SearchRequest, error) {
	if err := r.Validate(); err != nil {
		return SearchRequest{}, err
	}
	versions := make([]SearchVersion, len(r.Versions))
	for i, version := range r.Versions {
		versions[i] = version
		if version.Source != nil {
			copySource := *version.Source
			versions[i].Source = &copySource
		}
	}
	r.Versions = versions
	if r.DirectoryFormat != nil {
		format := *r.DirectoryFormat
		r.DirectoryFormat = &format
	}
	return r, nil
}

// Repeat создаёт новый запуск той же семантики с новым ненулевым id. Для буферов
// versions берутся из вновь закреплённых текущих roots; каталог требует nil/пустой
// список. Возвращает независимый snapshot либо ErrInvalid, включая повтор старого
// ID. Вызывающий выделяет глобально уникальный ID и удерживает новые root pins;
// прежний запрос/набор/полнота не изменяются.
func (r SearchRequest) Repeat(id uint64, versions []SearchVersion) (SearchRequest, error) {
	if id == 0 || id == r.ID {
		return SearchRequest{}, ErrInvalid
	}
	r.ID = id
	r.Versions = versions
	return r.Snapshot()
}

// Candidate представляет один проверенный файловым worker элемент каталога.
// Потоковый обход не строит список всего дерева в контроллере.
type Candidate struct {
	// Path — абсолютный путь элемента; не выводится в диагностике.
	Path string
	// Version закрепляет метаданные источника на момент обследования.
	Version source.SourceVersion
	// Link отмечает ссылку: её содержимое не открывается, даже при Recursive.
	Link bool
	// Error хранит явную причину пропуска обследования/доступа; nil допускает чтение.
	Error error
	// SkipReason уточняет закрытый безопасный код пропуска без текста OS ошибки.
	SkipReason string
}

// DirectoryWalker перечисляет элементы через ограниченный файловый worker.
// Walk принимает ctx, абсолютный root, recursive и синхронный visit; не следует
// ссылкам, не удерживает всё дерево и возвращает ошибки отмены/обхода/visit.
type DirectoryWalker interface {
	Walk(ctx context.Context, root string, recursive bool, visit func(Candidate) error) error
}

// SearchTarget обозначает снимок буфера либо ровно один дисковый файл.
type SearchTarget struct {
	// Version относится к buffer root или Source; Source всегда задан для диска.
	Version SearchVersion
	// Path пуст для буфера, абсолютен для файла на диске.
	Path string
}

// SkippedFile сохраняет причину пропуска отдельно от полноты результата.
type SkippedFile struct {
	// Path позволяет UI показать пользователю пропущенный файл, без логирования пути.
	Path string
	// Reason — безопасный код, не исходный текст ошибки с чувствительным путём.
	Reason string
}

// PlanArea перечисляет область request, не читая текст и не обращаясь к индексу.
// ctx управляет отменой; walker нужен только для Directory. emit получает снимок
// каждого источника, skipped — каждый пропуск; их ошибки немедленно останавливают
// планирование. Возвращает ошибку Validate/обхода/callback, сохраняя обработанный префикс.
func PlanArea(ctx context.Context, request SearchRequest, walker DirectoryWalker, emit func(SearchTarget) error, skipped func(SkippedFile) error) error {
	if ctx == nil || emit == nil || skipped == nil {
		return ErrInvalid
	}
	if err := request.Validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if request.Scope != DirectoryScope {
		for _, version := range request.Versions {
			if err := ctx.Err(); err != nil {
				return err
			}
			if version.Source != nil {
				copySource := *version.Source
				version.Source = &copySource
			}
			if err := emit(SearchTarget{Version: version}); err != nil {
				return err
			}
		}
		return nil
	}
	if walker == nil {
		return ErrInvalid
	}
	return walker.Walk(ctx, request.Directory, request.Recursive, func(candidate Candidate) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Worker обязан соблюдать область; повторная проверка не превращает недоверенный
		// ответ в путь вне root. Проверка lexical, запрет ссылок обеспечивает worker.
		relative, err := filepath.Rel(request.Directory, candidate.Path)
		if err != nil || !filepath.IsLocal(relative) || relative == "." && candidate.Error == nil && candidate.SkipReason == "" {
			return ErrInvalid
		}
		if !request.Recursive && filepath.Dir(relative) != "." {
			return ErrInvalid
		}
		reason := ""
		if candidate.Link {
			reason = "SymlinkSkipped"
		} else if candidate.Error != nil {
			reason = "AccessFailed"
		} else if candidate.Version.Validate() != nil {
			reason = "InvalidSource"
		}
		if candidate.SkipReason != "" {
			switch candidate.SkipReason {
			case "UnsupportedNameEncoding", "PrivateStateExcluded", "NotRegular":
				reason = candidate.SkipReason
			default:
				return ErrInvalid
			}
		}
		if reason != "" {
			return skipped(SkippedFile{Path: candidate.Path, Reason: reason})
		}
		version := candidate.Version
		return emit(SearchTarget{Path: candidate.Path, Version: SearchVersion{Source: &version}})
	})
}
