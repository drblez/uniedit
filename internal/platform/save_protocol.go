package platform

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/source"
)

// DTO не зависят от app/worker, чтобы файловый адаптер реализовал consumer port
// без циклических импортов. Пользовательские outcomes остаются в app.
type SaveStage string

const (
	SavePrepared       SaveStage = "Prepared"
	SaveVersionChecked SaveStage = "VersionChecked"
	SavePublishedStage SaveStage = "Published"
	SaveDurable        SaveStage = "Durable"
)

type SavePublication uint8

const (
	SavePublicationUnknown SavePublication = iota
	SaveNotPublished
	SavePublished
)

var ErrSaveConflict = errors.New("назначение изменилось")
var ErrSaveAsRequired = errors.New("требуется сохранение в новый локальный файл")

type SaveOptions struct {
	Existing bool
	Expected source.SourceVersion
}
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
type SaveRecorder interface {
	RecordSave(context.Context, SaveEvidence) error
}
