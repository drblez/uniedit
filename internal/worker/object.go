package worker

import (
	"context"
	"errors"
	"io"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/platform"
)

// Object — логическое имя private файла, не постоянный OS descriptor. Каждый
// вызов открывает capability, выполняет один шаг и подтверждает Close. Поэтому
// количество открытых документов не расходует все 16 файловых permits State.
// Неустановленный Close удерживает capability и запрещает дальнейшие обращения.
type Object struct {
	// mu сериализует transient операции и Seal.

	mu sync.Mutex
	// directory/name адресуют единственный private файл без постоянного fd.
	directory *RemoteDirectory
	name      platform.ObjectName
	// writable снимается Seal и проверяется до открытия write handle.
	writable bool
	// failed/unconfirmed удерживают причину и capability неизвестного Close.
	failed      error
	unconfirmed *RemoteFile
}

// Object создаёт логическую capability имени name без файлового I/O.
// writable разрешает будущую запись до Seal. Возвращает объект либо ErrProtocol
// при неверном имени/Directory; файл должен уже существовать перед первым use.
func (d *RemoteDirectory) Object(name platform.ObjectName, writable bool) (*Object, error) {
	if d == nil || d.reference == nil || name.Validate() != nil {
		return nil, ErrProtocol
	}
	return &Object{directory: d, name: name, writable: writable}, nil
}

// CreateObject создаёт файл name исключительно no-clobber, синхронизирует
// данные, закрывает handle и закрепляет имя Directory. ctx управляет I/O.
// Возвращает Object либо ошибку; ненулевой результат с ошибкой удерживает
// неподтверждённый handle и запрещает новые операции до обследования владельца.
func (d *RemoteDirectory) CreateObject(ctx context.Context, name platform.ObjectName) (*Object, error) {
	object, err := d.Object(name, true)
	if err != nil {
		return nil, err
	}
	file, err := d.OpenObject(ctx, name, platform.CreateNew)
	if file == nil {
		return nil, err
	}
	if err != nil {
		object.unconfirmed = file
		object.failed = err
		return object, err
	}
	if err = file.Sync(ctx); err != nil {
		object.unconfirmed = file
		object.failed = err
		return object, err
	}
	if err = file.Close(ctx); err != nil {
		object.unconfirmed = file
		object.failed = err
		return object, err
	}
	if err = d.Sync(ctx); err != nil {
		object.failed = err
		return object, err
	}
	return object, nil
}

// use сериализует один transient handle и удерживает его при неизвестном Close.
func (o *Object) use(ctx context.Context, write bool, action func(*RemoteFile) error) (failure error) {
	if o == nil || ctx == nil {
		return ErrProtocol
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.failed != nil {
		return o.failed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if write && !o.writable {
		return platform.ErrPermissions
	}
	mode := platform.ReadOnly
	if write {
		mode = platform.ReadWrite
	}
	file, err := o.directory.OpenObject(ctx, o.name, mode)
	if file == nil {
		return err
	}
	if err != nil {
		o.unconfirmed = file
		o.failed = err
		return err
	}
	failure = action(file)
	closeError := file.Close(ctx)
	if closeError != nil {
		o.unconfirmed = file
		o.failed = errors.Join(failure, closeError)
	}
	if write && failure != nil {
		o.failed = errors.Join(failure, closeError)
	}
	return errors.Join(failure, closeError)
}

// Size читает длину логического файла в bytes. ctx задаёт срок/отмену
// последовательности Open/Size/Close; возвращает размер либо ошибку любого шага.
func (o *Object) Size(ctx context.Context) (size uint64, err error) {
	err = o.use(ctx, false, func(file *RemoteFile) error { var err error; size, err = file.Size(ctx); return err })
	return
}

// ReadAt читает в caller-owned data по нулевому byte offset. ctx ограничивает
// Open/Read/Close; порция не превышает 256 КиБ. Возвращает число bytes и ошибку,
// включая EOF/неподтверждённый Close; data заимствуется только до возврата.
func (o *Object) ReadAt(ctx context.Context, data []byte, offset int64) (n int, err error) {
	err = o.use(ctx, false, func(file *RemoteFile) error { var err error; n, err = file.ReadAt(ctx, data, offset); return err })
	return
}

// WriteAt записывает заимствованные data по нулевому byte offset через
// отдельный handle. ctx задаёт отмену/I/O deadline; размер порции ≤256 КиБ.
// Возвращает число записанных bytes и ошибку записи/Close/Seal; Sync выполняется отдельно.
func (o *Object) WriteAt(ctx context.Context, data []byte, offset int64) (n int, err error) {
	err = o.use(ctx, true, func(file *RemoteFile) error {
		var err error
		n, err = file.WriteAt(ctx, data, offset)
		if err == nil && n != len(data) {
			err = io.ErrShortWrite
		}
		return err
	})
	return
}

// Sync открывает файл, выполняет flush и подтверждает Close в пределах ctx.
// Возвращает ошибку любого шага; nil подтверждает только этот файловый барьер,
// долговечность имени требует отдельного Directory.Sync.
func (o *Object) Sync(ctx context.Context) error {
	return o.use(ctx, true, func(file *RemoteFile) error { return file.Sync(ctx) })
}

// Seal меняет только право этой logical capability. Уже sealed store может
// открываться resolver исключительно ReadOnly; диск/имя остаются у State owner.
// Seal без I/O запрещает последующие записи в Object; чтение/Sync остаются
// доступными. Метод не объявляет файл durable и не меняет существующие данные.
func (o *Object) Seal() { o.mu.Lock(); defer o.mu.Unlock(); o.writable = false }
