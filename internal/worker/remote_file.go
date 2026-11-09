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

type operationContextKey struct{}

func WithOperationID(ctx context.Context, id uint64) context.Context {
	return context.WithValue(ctx, operationContextKey{}, id)
}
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

type remoteReference struct {
	mu                     sync.Mutex
	pool                   *Pool
	worker                 uint8
	generation, handle     uint64
	resources              []ResourceKey
	closed, closeAttempted bool
	closeError             error
}
type RemoteDirectory struct{ reference *remoteReference }
type RemoteFile struct {
	reference *remoteReference
	writable  bool
}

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

type RemoteInspector struct {
	Pool      *Pool
	Role      Role
	Resources []ResourceKey
}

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

func awaitCall(ctx context.Context, future *Future) (CallResult, error) {
	select {
	case result := <-future.result:
		return result, result.Err
	case <-ctx.Done():
		return CallResult{}, ctx.Err()
	}
}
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
func (p *Pool) OpenStateRoot(ctx context.Context, path string, resources []ResourceKey) (*RemoteDirectory, error) {
	return p.OpenRootForRole(ctx, StateRole, path, resources)
}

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

func (ref *remoteReference) call(ctx context.Context, command platform.Command, payload []byte, offset uint64, length uint32) (CallResult, error) {
	if ref.closed || ref.closeAttempted {
		return CallResult{}, platform.ErrClosed
	}
	if ref.pool.ownerExited(ref.worker, ref.generation) {
		return CallResult{}, platform.ErrClosed
	}
	return ref.send(ctx, command, payload, offset, length)
}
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
func (d *RemoteDirectory) Sync(ctx context.Context) error {
	d.reference.mu.Lock()
	defer d.reference.mu.Unlock()
	_, err := d.reference.call(ctx, platform.SyncDirectoryCommand, nil, 0, 0)
	return err
}
func (d *RemoteDirectory) Close(ctx context.Context) error {
	return d.reference.close(ctx, platform.CloseDirectoryCommand)
}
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
func (f *RemoteFile) Sync(ctx context.Context) error {
	f.reference.mu.Lock()
	defer f.reference.mu.Unlock()
	_, err := f.reference.call(ctx, platform.SyncCommand, nil, 0, 0)
	return err
}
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
