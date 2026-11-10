// Package result хранит подтверждённые строки поиска и immutable payload на диске.
// Число строк/совпадений не ограничено размером кэша или размером GUI страницы.
package result

import (
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/search"
)

var (
	// ErrInvalid означает нарушение контракта координат, версии или рабочей порции.
	ErrInvalid = errors.New("недопустимый запрос хранилища результатов")
	// ErrCorrupt запрещает выдачу повреждённой metadata/payload под видом результата.
	ErrCorrupt = errors.New("повреждены данные набора результатов")
	// ErrFailed запрещает запись после неподтверждённой записи/Sync до обследования.
	ErrFailed = errors.New("хранилище результатов требует обследования")
)

// Completeness описывает только полноту поиска, независимо от актуальности источника.
type Completeness string

const (
	// Queued — поиск ожидает допуска ресурсов.
	Queued Completeness = "Queued"
	// Running — поиск ещё обрабатывает область.
	Running Completeness = "Running"
	// Completed — вся принятая область обработана без ошибок и пропусков.
	Completed Completeness = "Completed"
	// Cancelled — пользователь остановил поиск, подтверждённый префикс сохранён.
	Cancelled Completeness = "Cancelled"
	// Incomplete — нехватка ресурса/времени прервала поиск без успешного усечения.
	Incomplete Completeness = "Incomplete"
	// Failed — операция завершилась ошибкой; прежние подтверждённые строки доступны.
	Failed Completeness = "Failed"
)

// Actuality отличает точную текущую версию от изменённого источника.
type Actuality string

const (
	// Current означает соответствие зафиксированным версиям.
	Current Actuality = "Current"
	// Stale требует проверки/повтора перед переходом в актуальный документ.
	Stale Actuality = "Stale"
)

// PayloadRef адресует immutable UTF-8 bytes или бинарные диапазоны в framed store.
// Хеш относится к логическим bytes, Offset — к первому frame в файле payload.
type PayloadRef struct {
	// Offset — абсолютная файловая позиция; Length — число логических bytes.
	Offset, Length uint64
	// SHA256 защищает весь логический blob; CRC каждого frame защищает случайное чтение.
	SHA256 [32]byte
}

// RangesRef закрепляет неограниченное число диапазонов без массива всей строки в RAM.
type RangesRef struct {
	// Payload содержит записи MatchRange фиксированной схемы; Count — их число.
	Payload PayloadRef
	Count   uint64
	// Revision/RootID связывают все диапазоны blob с одной версией исходного root.
	Revision document.Revision
	RootID   document.RootID
}

// MatchRange относится к одной ревизии и сохраняет известность преобразований.
type MatchRange struct {
	// Revision — версия, к которой относится Range.
	Revision document.Revision
	// Range адресует исходные pieces/root, не экранный UTF-8 буфер.
	Range document.DocRange
	// RawStart/RawEnd и UTF8Start/UTF8End — абсолютные byte offsets при Known=true.
	RawStart, RawEnd   document.Count
	UTF8Start, UTF8End document.Count
	// RunePosition — колонка начала в кодовых точках исходной SourceLine, с нуля.
	RunePosition document.Count
}

// ResultRow — одна исходная строка со всеми совпадениями. Текст и диапазоны
// принадлежат immutable store и остаются доступны после изменения исходника.
type ResultRow struct {
	// SourceID — непрозрачный ID файла/снимка, SourceLine — исходный номер с 1.
	SourceID, SourceLine uint64
	// Version закрепляет SourceVersion либо автономный root/revision.
	Version search.SearchVersion
	// Range охватывает исходный текст строки без EOL.
	Range document.DocRange
	// PayloadRef адресует все байты проекции строки, включая недопустимые в UTF-8,
	// а не сокращённый экранный preview.
	PayloadRef PayloadRef
	// MatchRangesRef содержит все диапазоны этой строки в порядке поиска.
	MatchRangesRef RangesRef
}

// ResultSet содержит метаданные набора отдельно от дисковой последовательности строк.
// Приложение может держать любое допущенное число наборов, минимум три.
type ResultSet struct {
	// ID и StoreGeneration адресуют собственное immutable поколение хранилища.
	ID, StoreGeneration uint64
	// Request сохраняет параметры этого запуска; повтор создаёт другой ID.
	Request search.SearchRequest
	// Versions — дисковый каталог версий; отдельные строки также закрепляют свою версию.
	Versions PayloadRef
	// Completeness и Actuality независимы: полный набор может стать устаревшим.
	Completeness Completeness
	Actuality    Actuality
	// Rows/Matches — подтверждённые uint64 счётчики, не размер RAM массива.
	Rows, Matches uint64
	// SkippedFiles — дисковый перечень пропусков, доступный порциями UI.
	SkippedFiles PayloadRef
}

// MarkStale отмечает смену источника без изменения полноты, счётчиков или payload.
func (set *ResultSet) MarkStale() { set.Actuality = Stale }

// Identity привязывает три файла к одному запуску и поколению.
type Identity struct {
	// SetID/Generation ненулевые; QuerySHA256 — канонический hash запроса/версий.
	SetID, Generation uint64
	QuerySHA256       [32]byte
}

// Backends предоставляет три принадлежащих worker файла. Владение дескрипторами,
// I/O deadlines и закрытие остаются у вызывающего, Store выполняет ограниченные вызовы.
type Backends struct {
	// Metadata содержит framed строки, Payload — immutable bytes/диапазоны,
	// Index — durable CommitBatch boundaries и страницы поиска по номеру строки.
	Metadata, Payload, Index document.PageBackend
}

// Boundary фиксирует единственный устойчивый префикс для checkpoint/экспорта.
type Boundary struct {
	// Rows/Matches — подтверждённые счётчики; нумерация строк store начинается с 0.
	Rows, Matches uint64
	// MetadataBytes/PayloadBytes/IndexBytes исключают неподтверждённый хвост.
	MetadataBytes, PayloadBytes, IndexBytes uint64
}
