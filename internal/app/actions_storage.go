package app

import (
	"context"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// RemoteEditStorage реализует EditStorage через capabilities State worker.
// Логическое имя не удерживает OS descriptor; физические leases закрываются
// на каждом чтении/записи. Один Pool владеет процессами и подтверждением Wait.
type RemoteEditStorage struct {
	// Directory — capability защищённого каталога поколения, не пользовательский путь.
	Directory *worker.RemoteDirectory
	// Pool — владелец I/O процессов; служит барьером перед удалением поколений.
	Pool *worker.Pool
}

// Create создаёт новый private объект name без перезаписи. ctx ограничивает
// I/O; возвращает PageBackend с начальным Sync/Close/name barrier либо ошибку.
// Ненулевой backend с ошибкой сохраняет владение неизвестной capability в Object.
func (s RemoteEditStorage) Create(ctx context.Context, name platform.ObjectName) (document.PageBackend, error) {
	return s.Directory.CreateObject(ctx, name)
}

// OpenStore открывает raw store по дескриптору d в режиме ReadOnly.
// ctx ограничивает I/O. Возвращает capability StoreFile или ошибку; ненулевой
// результат caller обязан Close даже при ошибке открытия/проверки.
func (s RemoteEditStorage) OpenStore(ctx context.Context, d document.StoreDescriptor) (session.StoreFile, error) {
	return openRemoteStore(ctx, s.Directory, d)
}

// openRemoteStore сохраняет реального владельца при ошибке и не превращает
// nil *RemoteFile в ненулевой StoreFile: cleanup обязан различать эти исходы.
func openRemoteStore(ctx context.Context, directory *worker.RemoteDirectory, d document.StoreDescriptor) (session.StoreFile, error) {
	kind := platform.AddObject
	if d.Kind == document.BasePiece {
		kind = platform.BaseObject
	}
	file, err := directory.OpenObject(ctx, platform.ObjectName{Kind: kind, ID: d.ID, Generation: d.Generation}, platform.ReadOnly)
	if file == nil {
		return nil, err
	}
	return file, err
}

// SyncNames выполняет барьер имён Directory. ctx задаёт отмену/deadline;
// результат nil подтверждает долговечность созданных имён, ошибка её не подтверждает.
func (s RemoteEditStorage) SyncNames(ctx context.Context) error { return s.Directory.Sync(ctx) }

// Wait ожидает подтверждённого завершения владельцев Pool в пределах ctx.
// Возвращает ошибку deadline/IOStalled/остановки; сам вызов не останавливает workers
// и не разрешает удалять файлы по факту одного лишь запроса Kill.
func (s RemoteEditStorage) Wait(ctx context.Context) error { return s.Pool.Wait(ctx) }
