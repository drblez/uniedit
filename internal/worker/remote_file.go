package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// operationContextKey изолирует числовой operation ID от сторонних context keys.
type operationContextKey struct{}

// WithOperationID возвращает дочерний от обязательного ctx контекст с числовым id.
// Ненулевой id обязателен для последующих RPC; wrapper сам его не валидирует.
// Отдельный cancel не создаётся, исходный контекст не изменяется.
func WithOperationID(ctx context.Context, id uint64) context.Context {
	return context.WithValue(ctx, operationContextKey{}, id)
}

// stopContextKey хранит контекст остановки для Detached.
type stopContextKey struct{}

// WithStop возвращает дочерний от ctx контекст, завершающие шаги которого
// (Detached) прерываются только отменой stop: остановкой задания пользователем
// или его согласием прервать долгую операцию при закрытии приложения.
func WithStop(ctx, stop context.Context) context.Context {
	return context.WithValue(ctx, stopContextKey{}, stop)
}

// Detached возвращает контекст завершающих шагов операции (Close, Abort,
// фиксация): он сохраняет значения ctx, не отменяется вместе с ctx и прерывается
// только контекстом остановки из WithStop либо возвращённой функцией. Срока по
// часам нет: при загруженном процессоре фиксированный срок давал отказ исправного
// завершающего шага, а зависший вызов останавливает пользователь.
func Detached(ctx context.Context) (context.Context, context.CancelFunc) {
	detached, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop, _ := ctx.Value(stopContextKey{}).(context.Context)
	if stop == nil {
		return detached, cancel
	}
	release := context.AfterFunc(stop, cancel)
	return detached, func() {
		release()
		cancel()
	}
}

// operationID извлекает ненулевой RPC ID, отвергая nil контекст и отсутствие binding.
func operationID(ctx context.Context) (uint64, error) {
	if ctx == nil {
		return 0, ErrProtocol
	}
	id, _ := ctx.Value(operationContextKey{}).(uint64)
	if id == 0 {
		return 0, ErrProtocol
	}
	return id, nil
}

// remoteReference удерживает handle одного worker/generation и его pool/resources.
// mu сериализует RPC и close flags; closed подтверждает освобождение,
// closeAttempted/closeError сохраняют единственный физический исход Close.
// После неизвестного Close новый запрос запрещён до подтверждённого Wait.
type remoteReference struct {
	mu                     sync.Mutex
	pool                   *Pool
	worker                 uint8
	generation, handle     uint64
	resources              []ResourceKey
	closed, closeAttempted bool
	closeError             error
}

// RemoteDirectory — заимствованная RPC capability защищённого каталога через
// reference. Все непустые RPC требуют ctx с WithOperationID; caller удерживает
// pool и physical generation до Close/Wait. Объект не содержит путь или os.File.
type RemoteDirectory struct{ reference *remoteReference }

// RemoteFile связывает reference одного physical generation с правом writable.
// Все непустые RPC требуют ctx с WithOperationID; caller владеет capability
// до подтверждённого Close/Wait. Ошибка RPC не разрешает менять worker за handle.
type RemoteFile struct {
	reference *remoteReference
	writable  bool
}

// OpenSource под ctx с operation ID открывает path через worker роли role,
// закрепляя resources до подтверждённого завершения. Возвращает RemoteFile
// либо ошибку допуска/RPC/файла; ненулевой file даже вместе с ошибкой остаётся
// owned и требует Close/Wait. Ошибка без ответа не доказывает отсутствие эффекта.
// Контроллер не получает os.File, последующие запросы привязаны к тому же generation.
func (p *Pool) OpenSource(ctx context.Context, role Role, path string, resources []ResourceKey) (*RemoteFile, error) {
	id, err := operationID(ctx)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(platform.OpenRootArgs{Path: path})
	if err != nil {
		return nil, ErrProtocol
	}
	ticket, err := p.Submit(ctx, role, resources, Frame{Header: Header{Kind: StartMessage, OperationID: id, Command: string(platform.OpenSourceCommand)}, Payload: payload})
	if err != nil {
		return nil, err
	}
	result, err := awaitCall(ctx, ticket.Future)
	if result.Frame.Header.Handle == 0 {
		if err == nil {
			err = ErrProtocol
		}
		return nil, err
	}
	ref := &remoteReference{pool: p, worker: ticket.WorkerID, generation: ticket.Generation, handle: result.Frame.Header.Handle, resources: append([]ResourceKey(nil), resources...)}
	return &RemoteFile{reference: ref}, err
}

// SourceMetadata получает проверенные identity/права/размер источника под ctx
// с operation ID. Возвращает Metadata либо ошибку RPC/протокола; успешный ответ
// обновляет resource key известным томом. Содержимое текста не передаётся,
// актуальность пользовательской SourceVersion caller проверяет отдельно.
func (f *RemoteFile) SourceMetadata(ctx context.Context) (source.Metadata, error) {
	f.reference.mu.Lock()
	defer f.reference.mu.Unlock()
	result, err := f.reference.call(ctx, platform.SourceMetadataCommand, nil, 0, 0)
	if err != nil {
		return source.Metadata{}, err
	}
	var metadata source.Metadata
	if err = decodeReply(result.Frame.Payload, &metadata); err != nil {
		return source.Metadata{}, err
	}
	if metadata.Identity.Validate() != nil || !metadata.Regular {
		return source.Metadata{}, ErrProtocol
	}
	f.reference.resources = []ResourceKey{{VolumeID: metadata.Identity.VolumeID, Generation: 1, Known: true}}
	return metadata, nil
}

// RemoteInspector реализует source.Inspector через заимствованный Pool, Role
// и Resources ограниченных worker запросов. Inspect открывает/закрывает
// собственный RemoteFile, не создавая второго владельца текста документа.
type RemoteInspector struct {
	Pool      *Pool
	Role      Role
	Resources []ResourceKey
}

// Inspect под ctx проверяет path через Pool/Role/Resources инспектора.
// Возвращает Metadata или ошибку открытия/metadata/Close, объединяя причины.
// Открытый RemoteFile закрывается даже при ошибке; неизвестный физический Close
// caller разрешает через контролируемый Wait владельца, не слепой повтор.
func (i RemoteInspector) Inspect(ctx context.Context, path string) (source.Metadata, error) {
	if i.Pool == nil {
		return source.Metadata{}, ErrProtocol
	}
	file, err := i.Pool.OpenSource(ctx, i.Role, path, i.Resources)
	if file == nil {
		return source.Metadata{}, err
	}
	if err != nil {
		return source.Metadata{}, errors.Join(err, file.Close(ctx))
	}
	metadata, err := file.SourceMetadata(ctx)
	closeError := file.Close(ctx)
	if err != nil || closeError != nil {
		return source.Metadata{}, errors.Join(err, closeError)
	}
	return metadata, nil
}

// awaitCall ожидает один терминальный result либо ctx; отмена ожидания не
// равна физическому выходу owner и не передаёт право освободить его ресурсы.
func awaitCall(ctx context.Context, future *Future) (CallResult, error) {
	select {
	case result := <-future.result:
		return result, result.Err
	case <-ctx.Done():
		return CallResult{}, ctx.Err()
	}
}

// ownerExited проверяет generation и фактический Wait, не считая Kill подтверждением выхода.
func (p *Pool) ownerExited(worker uint8, generation uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if worker < 1 || worker > 4 {
		return false
	}
	slot := p.slots[worker-1]
	if generation < slot.generation {
		return true
	}
	if generation != slot.generation {
		return false
	}
	snapshot := slot.supervisor.Snapshot()
	return !snapshot.Alive && snapshot.WaitConfirmed
}

// OpenStateRoot открывает защищённый абсолютный path в StateRole под ctx
// с operation ID и resources. Возвращает RemoteDirectory либо ошибку;
// ненулевая directory сохраняет владение даже вместе с ошибкой и требует Close/Wait.
// Файлы состояния открываются отдельными OpenObject, не абсолютными путями.
func (p *Pool) OpenStateRoot(ctx context.Context, path string, resources []ResourceKey) (*RemoteDirectory, error) {
	return p.OpenRootForRole(ctx, StateRole, path, resources)
}

// OpenRootForRole открывает защищённый path в указанной role под ctx
// с operation ID и resources; права конкретной роли проверяет worker policy.
// Возвращает RemoteDirectory, привязанную к физическим worker/generation,
// либо ошибку. Ненулевой результат с ошибкой также требует Close/Wait.
func (p *Pool) OpenRootForRole(ctx context.Context, role Role, path string, resources []ResourceKey) (*RemoteDirectory, error) {
	id, err := operationID(ctx)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(platform.OpenRootArgs{Path: path})
	if err != nil {
		return nil, ErrProtocol
	}
	ticket, err := p.Submit(ctx, role, resources, Frame{Header: Header{Kind: StartMessage, OperationID: id, Command: string(platform.OpenRootCommand)}, Payload: payload})
	if err != nil {
		return nil, err
	}
	result, err := awaitCall(ctx, ticket.Future)
	if result.Frame.Header.Handle == 0 {
		if err == nil {
			err = ErrProtocol
		}
		return nil, err
	}
	ref := &remoteReference{pool: p, worker: ticket.WorkerID, generation: ticket.Generation, handle: result.Frame.Header.Handle, resources: append([]ResourceKey(nil), resources...)}
	return &RemoteDirectory{reference: ref}, err
}

// call запрещает обращение после Close/попытки Close/выхода generation до send.
func (ref *remoteReference) call(ctx context.Context, command platform.Command, payload []byte, offset uint64, length uint32) (CallResult, error) {
	if ref.closed || ref.closeAttempted {
		return CallResult{}, platform.ErrClosed
	}
	if ref.pool.ownerExited(ref.worker, ref.generation) {
		return CallResult{}, platform.ErrClosed
	}
	return ref.send(ctx, command, payload, offset, length)
}

// send выдаёт один RPC тому же worker/generation с operation ID и проверяет
// команду терминального ответа; ожидание ctx не заменяет физическое обследование.
func (ref *remoteReference) send(ctx context.Context, command platform.Command, payload []byte, offset uint64, length uint32) (CallResult, error) {
	id, err := operationID(ctx)
	if err != nil {
		return CallResult{}, err
	}
	ticket, err := ref.pool.SubmitTo(ctx, ref.worker, ref.generation, ref.resources, Frame{Header: Header{Kind: StartMessage, OperationID: id, Command: string(command), Handle: ref.handle, Offset: offset, ReadBytes: length}, Payload: payload})
	if err != nil {
		return CallResult{}, err
	}
	result, err := awaitCall(ctx, ticket.Future)
	if err != nil {
		return result, err
	}
	if result.Frame.Header.Command != string(command) {
		return CallResult{}, ErrProtocol
	}
	return result, nil
}

// close сериализует единственную попытку физического Close; повтор после
// неизвестного исхода возвращает сохранённую ошибку, до подтверждённого Wait.
func (ref *remoteReference) close(ctx context.Context, command platform.Command) error {
	if ctx == nil {
		return ErrProtocol
	}
	ref.mu.Lock()
	defer ref.mu.Unlock()
	if ref.closed {
		return nil
	}
	if ref.pool.ownerExited(ref.worker, ref.generation) {
		ref.closed = true
		return nil
	}
	if ref.closeAttempted {
		return ref.closeError
	}
	if _, err := operationID(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// После передачи запроса исход может быть неизвестен; повтор Close не выдаётся.
	ref.closeAttempted = true
	_, err := ref.send(ctx, command, nil, 0, 0)
	ref.closeError = err
	if err == nil {
		ref.closed = true
	}
	return err
}

// OpenObject под ctx с operation ID открывает private name в режиме mode
// ReadOnly/ReadWrite/CreateNew/OpenOrCreate той же directory capability.
// Возвращает RemoteFile либо ошибку; ненулевой результат даже при ошибке
// остаётся owned. Имя/режим проверяются до RPC, файловый backend не передаётся в Go.
func (d *RemoteDirectory) OpenObject(ctx context.Context, name platform.ObjectName, mode platform.OpenMode) (*RemoteFile, error) {
	d.reference.mu.Lock()
	defer d.reference.mu.Unlock()
	if name.Validate() != nil || mode > platform.OpenOrCreate {
		return nil, ErrProtocol
	}
	payload, err := json.Marshal(platform.OpenObjectArgs{Name: name, Mode: mode})
	if err != nil {
		return nil, ErrProtocol
	}
	result, err := d.reference.call(ctx, platform.OpenObjectCommand, payload, 0, 0)
	if result.Frame.Header.Handle == 0 {
		if err == nil {
			err = ErrProtocol
		}
		return nil, err
	}
	ref := &remoteReference{pool: d.reference.pool, worker: d.reference.worker, generation: d.reference.generation, handle: result.Frame.Header.Handle, resources: append([]ResourceKey(nil), d.reference.resources...)}
	return &RemoteFile{reference: ref, writable: mode != platform.ReadOnly}, err
}

// Sync закрепляет имена созданных объектов до использования их как durable journal.
// Sync под ctx с operation ID подтверждает directory barrier имён через State.
// Возвращает ошибку прав/протокола/I/O/отмены либо nil; это не Sync содержимого
// каждого объекта, который caller выполняет отдельно до записи durable ссылки.
func (d *RemoteDirectory) Sync(ctx context.Context) error {
	d.reference.mu.Lock()
	defer d.reference.mu.Unlock()
	_, err := d.reference.call(ctx, platform.SyncDirectoryCommand, nil, 0, 0)
	return err
}

// Close под ctx с operation ID закрывает directory capability, не удаляя объекты.
// Возвращает исход единственной попытки либо nil при уже подтверждённом выходе
// owner. Ошибка сохраняет владение до Wait; повтор не выдаёт новый Close syscall.
func (d *RemoteDirectory) Close(ctx context.Context) error {
	return d.reference.close(ctx, platform.CloseDirectoryCommand)
}

// Space под ctx с operation ID возвращает DiskSpace с bytes и временем измерения
// либо ошибку RPC/схемы. Проверяются AvailableBytes≤CapacityBytes и ненулевое
// ObservedAt; свежесть снимка и резерв свободного места проверяет DiskGovernor.
func (d *RemoteDirectory) Space(ctx context.Context) (platform.DiskSpace, error) {
	d.reference.mu.Lock()
	defer d.reference.mu.Unlock()
	result, err := d.reference.call(ctx, platform.SpaceCommand, nil, 0, 0)
	if err != nil {
		return platform.DiskSpace{}, err
	}
	var space platform.DiskSpace
	if err = decodeReply(result.Frame.Payload, &space); err != nil {
		return platform.DiskSpace{}, err
	}
	if space.AvailableBytes > space.CapacityBytes || space.ObservedAt.IsZero() {
		return platform.DiskSpace{}, ErrProtocol
	}
	return space, nil
}

// decodeReply декодирует ровно один JSON без неизвестных полей/хвоста;
// внешний текст ошибки parser заменяется безопасным ErrProtocol.
func decodeReply(payload []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return ErrProtocol
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return ErrProtocol
	}
	return nil
}

// ReadAt под ctx с operation ID заполняет заимствованный data≤256 КиБ с
// неотрицательного byte offset. Возвращает bytes и ошибку/EOF; payload проверяется
// до копирования, короткий ответ без EOF — ErrProtocol. Пустой data даёт 0,nil;
// физический owner и поколение остаются прежними.
func (f *RemoteFile) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if offset < 0 || len(data) > MaxPayloadBytes || uint64(len(data)) > uint64(math.MaxInt64-offset) {
		return 0, ErrProtocol
	}
	if len(data) == 0 {
		return 0, nil
	}
	f.reference.mu.Lock()
	defer f.reference.mu.Unlock()
	result, err := f.reference.call(ctx, platform.ReadAtCommand, nil, uint64(offset), uint32(len(data)))
	if err != nil {
		return 0, err
	}
	if len(result.Frame.Payload) > len(data) || len(result.Frame.Payload) < len(data) && !result.Frame.Header.EOF {
		return 0, ErrProtocol
	}
	n := copy(data, result.Frame.Payload)
	if result.Frame.Header.EOF {
		return n, io.EOF
	}
	return n, nil
}

// WriteAt под ctx с operation ID пишет заимствованный data≤256 КиБ по byte
// offset≥0 только writable capability. Возвращает полный размер либо ошибку;
// неподтверждённый/неполный count не является успешной записью и не разрешает retry.
// Пустой data даёт 0,nil. Транспорт удерживает собственную копию до терминального исхода.
func (f *RemoteFile) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if offset < 0 || len(data) > MaxPayloadBytes || uint64(len(data)) > uint64(math.MaxInt64-offset) {
		return 0, ErrProtocol
	}
	if len(data) == 0 {
		return 0, nil
	}
	f.reference.mu.Lock()
	defer f.reference.mu.Unlock()
	if !f.writable {
		return 0, ErrProtocol
	}
	result, err := f.reference.call(ctx, platform.WriteAtCommand, data, uint64(offset), 0)
	if err != nil {
		return 0, err
	}
	var count struct{ Bytes int }
	if err = decodeReply(result.Frame.Payload, &count); err != nil || count.Bytes != len(data) {
		return 0, ErrProtocol
	}
	return count.Bytes, nil
}

// Sync под ctx с operation ID подтверждает содержимое одного файла либо
// возвращает ошибку RPC/I/O/отмены. Не публикует имя и не заменяет directory Sync
// или WAL commit; при неизвестном исходе caller сохраняет owner до Wait.
func (f *RemoteFile) Sync(ctx context.Context) error {
	f.reference.mu.Lock()
	defer f.reference.mu.Unlock()
	_, err := f.reference.call(ctx, platform.SyncCommand, nil, 0, 0)
	return err
}

// Shrink усекает собственный writable CacheObject до size, не увеличивая файл.
// ctx задаёт отмену/deadline. Caller предварительно подтверждает выход прежних
// owners и отсутствие pins за size; service дополнительно проверяет capability.
// Возвращает ошибку прав/границ/I/O, после отказа нужен осмотр нового owner.
func (f *RemoteFile) Shrink(ctx context.Context, size uint64) error {
	if size > math.MaxInt64 || !f.writable {
		return ErrProtocol
	}
	f.reference.mu.Lock()
	defer f.reference.mu.Unlock()
	_, err := f.reference.call(ctx, platform.ShrinkCacheCommand, nil, size, 0)
	return err
}

// Size под ctx с operation ID возвращает длину bytes≤MaxInt64 либо ошибку
// RPC/контекста/схемы. Не читает содержимое, не подтверждает неизменность версии.
func (f *RemoteFile) Size(ctx context.Context) (uint64, error) {
	f.reference.mu.Lock()
	defer f.reference.mu.Unlock()
	result, err := f.reference.call(ctx, platform.SizeCommand, nil, 0, 0)
	if err != nil {
		return 0, err
	}
	var count struct{ Bytes uint64 }
	if err = decodeReply(result.Frame.Payload, &count); err != nil || count.Bytes > math.MaxInt64 {
		return 0, ErrProtocol
	}
	return count.Bytes, nil
}

// Close под ctx с operation ID закрывает file capability, не удаляя данные.
// Возвращает результат единственной попытки; ошибка остаётся до подтверждённого
// выхода generation. Повтор Close после неизвестного исхода не повторяет syscall.
func (f *RemoteFile) Close(ctx context.Context) error {
	return f.reference.close(ctx, platform.CloseFileCommand)
}

// LockSession запрашивает неблокирующий эксклюзивный lock private registry у
// State worker. ctx управляет RPC/deadline. Возвращает ошибку конкуренции/прав/I/O;
// после успеха caller удерживает RemoteFile до конца сеанса, включая shutdown Sync.
func (f *RemoteFile) LockSession(ctx context.Context) error {
	f.reference.mu.Lock()
	defer f.reference.mu.Unlock()
	_, err := f.reference.call(ctx, platform.LockSessionCommand, nil, 0, 0)
	return err
}

// RemoveCache удаляет только производный CacheObject name в пределах ctx.
// Caller подтверждает Close всех собственных читателей до вызова; служба также
// отклоняет открытый объект своего процесса. Возвращает ошибку прав/I/O/контекста,
// не является средством удаления пользовательских файлов или recovery stores.
func (d *RemoteDirectory) RemoveCache(ctx context.Context, name platform.ObjectName) error {
	if name.Kind != platform.CacheObject || name.Validate() != nil {
		return ErrProtocol
	}
	payload, err := json.Marshal(name)
	if err != nil {
		return ErrProtocol
	}
	d.reference.mu.Lock()
	defer d.reference.mu.Unlock()
	_, err = d.reference.call(ctx, platform.RemoveCacheCommand, payload, 0, 0)
	return err
}

// SyncCache закрепляет имена CacheObject, созданных этой directory capability.
// ctx управляет I/O и отменой. Возвращает отказ для readonly/чужой области или
// capability без собственных cache writes; общий SyncDirectory остаётся только State.
func (d *RemoteDirectory) SyncCache(ctx context.Context) error {
	d.reference.mu.Lock()
	defer d.reference.mu.Unlock()
	_, err := d.reference.call(ctx, platform.SyncCacheDirectoryCommand, nil, 0, 0)
	return err
}

// WorkerBinding возвращает opaque owner ID и его поколение для Close/Wait проверки.
// Метод не выполняет I/O и не переносит handle на новый процесс. Для nil file
// возвращает (0,0); caller может отвергнуть такой binding как недопустимый.
func (f *RemoteFile) WorkerBinding() (uint8, uint64) {
	if f == nil || f.reference == nil {
		return 0, 0
	}
	f.reference.mu.Lock()
	defer f.reference.mu.Unlock()
	return f.reference.worker, f.reference.generation
}
