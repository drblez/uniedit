package platform

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/source"
)

// DTO не зависят от app/worker, чтобы файловый адаптер реализовал consumer port
// без циклических импортов. Пользовательские outcomes остаются в app.
type SaveStage string

// Этапы Save: SavePrepared — temp готов, SaveVersionChecked — версия
// назначения проверена, SavePublishedStage — имена изменены, SaveDurable —
// подтверждён barrier. Ни один ранний этап не означает успешный Save.
const (
	SavePrepared       SaveStage = "Prepared"
	SaveVersionChecked SaveStage = "VersionChecked"
	SavePublishedStage SaveStage = "Published"
	SaveDurable        SaveStage = "Durable"
)

// SavePublication различает подтверждённый физический исход изменения имён.
type SavePublication uint8

// SavePublicationUnknown требует обследования; SaveNotPublished доказывает
// отсутствие публикации, SavePublished подтверждает её. Отмена не равна отказу.
const (
	SavePublicationUnknown SavePublication = iota
	SaveNotPublished
	SavePublished
)

// ErrSaveConflict — назначение изменилось.
var ErrSaveConflict = errors.New("назначение изменилось")

// ErrSaveAsRequired — требуется сохранение в новый локальный файл.
var ErrSaveAsRequired = errors.New("требуется сохранение в новый локальный файл")

// SaveOptions задаёт Existing и Expected — наблюдаемую версию с полным
// hash существующего назначения; для нового файла Expected должен быть нулевым.
type SaveOptions struct {
	Existing bool
	Expected source.SourceVersion
}

// SaveTemp — собственный draft файл. WriteAt(ctx, data, byte offset)
// возвращает число байтов и ошибку; Sync(ctx) подтверждает содержимое,
// Close(ctx) — закрытие. Любая ошибка требует обследования, не слепого повтора.
type SaveTemp interface {
	WriteAt(context.Context, []byte, int64) (int, error)
	Sync(context.Context) error
	Close(context.Context) error
}

// SaveEvidence передаётся в durable journal до изменения имён. Тексты путей
// принадлежат локальному manifest и не предназначены для логов/метрик.
type SaveEvidence struct {
	OperationID                          uint64
	Destination, Temp, Backup            string
	PhysicalDirectory, ReplacementBackup string
	MetadataSHA256                       [32]byte
	Stage                                SaveStage
	Options                              SaveOptions
	TempIdentity, BackupIdentity         source.FileIdentity
	TransactionDirectoryIdentity         source.FileIdentity
	TempBytes                            uint64
	TempSHA256                           [32]byte
	Armed                                bool
}

// SaveRecorder принимает RecordSave(ctx, evidence) до/после публикации имён.
// Возвращённая ошибка запрещает продвижение протокола; полные пути сохраняются
// только в private журнале и не должны попадать в диагностику.
type SaveRecorder interface {
	RecordSave(context.Context, SaveEvidence) error
}
