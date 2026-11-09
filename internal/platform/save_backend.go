package platform

import "context"

import "git.drblez.ru/drblez/uniedit/internal/source"

// NativeSave — одна capability State owner. Close закрывает только handles;
// удаление original/temp/backup/manifest не входит в этот интерфейс.
type NativeSave interface {
	CreateTemp(context.Context) (SaveTemp, error)
	RecordStage(context.Context, SaveStage) error
	CheckDestination(context.Context, SaveOptions) error
	ArmPublication(context.Context, SaveOptions) error
	Publish(context.Context, SaveOptions) (SavePublication, error)
	VerifyPublished(context.Context) error
	SyncPublication(context.Context) error
	Close(context.Context) error
	// PublishedVersion возвращает наблюдаемую identity/mtime/full hash проверенного
	// назначения и true только после durable journal. При false version нулевая;
	// метод не выполняет I/O и не обещает CAS против последующего внешнего writer.
	PublishedVersion() (source.SourceVersion, bool)
}
