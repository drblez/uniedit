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
