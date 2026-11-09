package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
)

type Command string

const (
	OpenSourceCommand     Command = "OpenSource"
	SourceMetadataCommand Command = "SourceMetadata"
)

const (
	OpenRootCommand       Command = "OpenStateRoot"
	OpenObjectCommand     Command = "OpenStateObject"
	ReadAtCommand         Command = "ReadAt"
	WriteAtCommand        Command = "WriteAt"
	SyncCommand           Command = "Sync"
	SyncDirectoryCommand  Command = "SyncDirectory"
	SizeCommand           Command = "Size"
	CloseFileCommand      Command = "CloseFile"
	CloseDirectoryCommand Command = "CloseDirectory"
	SpaceCommand          Command = "DiskSpace"
	MemoryCommand         Command = "Memory"
	// LockSessionCommand получает OS lock registry до чтения/изменения сеанса.
	LockSessionCommand Command = "LockSession"
	// RemoveCacheCommand удаляет только производные CacheObject после Close владельцев.
	RemoveCacheCommand Command = "RemoveCache"
	// SyncCacheDirectoryCommand закрепляет только имена кэша, созданные этой capability.
	SyncCacheDirectoryCommand Command = "SyncCacheDirectory"
)

func (c Command) Valid() bool {
	if c == OpenSourceCommand || c == SourceMetadataCommand {
		return true
	}
	switch c {
	case SyncCacheDirectoryCommand, RemoveCacheCommand, LockSessionCommand, OpenRootCommand, OpenObjectCommand, ReadAtCommand, WriteAtCommand, SyncCommand, SizeCommand, CloseFileCommand, CloseDirectoryCommand, SpaceCommand, MemoryCommand, SyncDirectoryCommand:
		return true
	}
	return false
}

type ServiceRequest struct {
	Command        Command
	Handle, Offset uint64
	ReadBytes      uint32
	Payload        []byte
}
type ServiceReply struct {
	Handle  uint64
	Payload []byte
	EOF     bool
}
type OpenRootArgs struct{ Path string }
type OpenObjectArgs struct {
	Name ObjectName
	Mode OpenMode
}
type serviceObject struct {
	source    *LocalFile
	directory *StateDir
	file      *StateFile
	name      ObjectName
	mode      OpenMode
	sealed    bool
	// cacheNames отмечает собственные изменения имён производных CacheObject этого каталога.
	cacheNames bool
}

// Capability metadata, без Stat. Sealed cache доступен только для чтения/Close.
func (s *IOService) StateObjectInfo(handle uint64) (ObjectName, OpenMode, bool, error) {
	object, ok := s.objects[handle]
	if !ok || object.file == nil {
		return ObjectName{}, 0, false, ErrInvalid
	}
	return object.name, object.mode, object.sealed, nil
}
func (s *IOService) SealCacheObject(handle uint64) error {
	object, ok := s.objects[handle]
	if !ok || object.file == nil || object.name.Kind != CacheObject || object.mode == ReadOnly || object.sealed {
		return ErrInvalid
	}
	object.sealed = true
	s.objects[handle] = object
	return nil
}

// IOService запускается только внутри worker. Регистрируется даже возвращённый
// вместе с ошибкой владелец: caller получает handle для последующего Close/Wait.
type IOService struct {
	objects map[uint64]serviceObject
	next    uint64
	policy  ServicePolicy
}

type ServicePolicy struct{ ReadOnly, StateWriter bool }

func NewIOService(policy ServicePolicy) *IOService {
	return &IOService{objects: make(map[uint64]serviceObject), next: 1, policy: policy}
}
func decodeArgs(payload []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return ErrInvalid
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return ErrInvalid
	}
	return nil
}
func (s *IOService) keep(object serviceObject) (uint64, error) {
	if len(s.objects) >= 16 || s.next == math.MaxUint64 {
		return 0, ErrInvalid
	}
	id := s.next
	s.next++
	s.objects[id] = object
	return id, nil
}
func (s *IOService) Execute(ctx context.Context, gate IOGate, request ServiceRequest) (ServiceReply, error) {
	if ctx == nil || gate == nil || !request.Command.Valid() || request.ReadBytes > 256<<10 || len(request.Payload) > 256<<10 || request.Offset > math.MaxInt64 {
		return ServiceReply{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return ServiceReply{}, err
	}
	if request.Command == OpenSourceCommand {
		if len(s.objects) >= 16 {
			return ServiceReply{}, ErrInvalid
		}
		var args OpenRootArgs
		if err := decodeArgs(request.Payload, &args); err != nil {
			return ServiceReply{}, err
		}
		file, err := OpenLocalSource(ctx, gate, args.Path)
		if file == nil {
			return ServiceReply{}, err
		}
		id, keepError := s.keep(serviceObject{source: file})
		if keepError != nil {
			return ServiceReply{}, keepError
		}
		return ServiceReply{Handle: id}, err
	}
	if request.Command == MemoryCommand {
		var args MemoryArgs
		if err := decodeArgs(request.Payload, &args); err != nil {
			return ServiceReply{}, err
		}
		memory, err := CollectMemory(ctx, gate, args.PIDs)
		if err != nil {
			return ServiceReply{}, err
		}
		payload, err := json.Marshal(memory)
		return ServiceReply{Payload: payload}, err
	}
	if s.policy.ReadOnly && (request.Command == WriteAtCommand || request.Command == SyncCommand) {
		return ServiceReply{}, ErrPermissions
	}
	if request.Command == OpenRootCommand {
		if len(s.objects) >= 16 {
			return ServiceReply{}, ErrInvalid
		}
		var args OpenRootArgs
		if err := decodeArgs(request.Payload, &args); err != nil {
			return ServiceReply{}, err
		}
		var dir *StateDir
		var err error
		if s.policy.StateWriter {
			dir, err = OpenStateRoot(ctx, gate, args.Path)
		} else {
			dir, err = OpenExistingStateRoot(ctx, gate, args.Path)
		}
		if dir == nil {
			return ServiceReply{}, err
		}
		id, keepError := s.keep(serviceObject{directory: dir})
		if keepError != nil {
			return ServiceReply{}, keepError
		}
		return ServiceReply{Handle: id}, err
	}
	object, ok := s.objects[request.Handle]
	if !ok {
		return ServiceReply{}, ErrInvalid
	}
	if object.source != nil {
		return s.executeSource(ctx, request, object.source)
	}
	switch request.Command {
	case OpenObjectCommand:
		if object.directory == nil || len(s.objects) >= 16 {
			return ServiceReply{}, ErrInvalid
		}
		var args OpenObjectArgs
		if err := decodeArgs(request.Payload, &args); err != nil {
			return ServiceReply{}, err
		}
		if args.Mode == OpenOrCreate && (!s.policy.StateWriter || args.Name.Kind != ManifestObject) {
			return ServiceReply{}, ErrPermissions
		}
		if s.policy.ReadOnly && args.Mode != ReadOnly || args.Mode != ReadOnly && !s.policy.StateWriter && args.Name.Kind != CacheObject && args.Name.Kind != TemporaryObject {
			return ServiceReply{}, ErrPermissions
		}
		file, err := object.directory.OpenObject(ctx, args.Name, args.Mode)
		if file == nil {
			return ServiceReply{}, err
		}
		if args.Name.Kind == CacheObject && args.Mode == CreateNew {
			object.cacheNames = true
			s.objects[request.Handle] = object
		}
		id, keepError := s.keep(serviceObject{file: file, name: args.Name, mode: args.Mode})
		if keepError != nil {
			return ServiceReply{}, keepError
		}
		return ServiceReply{Handle: id}, err
	case RemoveCacheCommand:
		if object.directory == nil || s.policy.ReadOnly {
			return ServiceReply{}, ErrPermissions
		}
		var name ObjectName
		if err := decodeArgs(request.Payload, &name); err != nil {
			return ServiceReply{}, err
		}
		if name.Kind != CacheObject || name.Validate() != nil {
			return ServiceReply{}, ErrPermissions
		}
		for _, candidate := range s.objects {
			if candidate.file != nil && candidate.name == name {
				return ServiceReply{}, ErrClosed
			}
		}
		return ServiceReply{}, object.directory.RemoveCache(ctx, name)
	case SyncCacheDirectoryCommand:
		if object.directory == nil || s.policy.ReadOnly || !object.cacheNames || request.Offset != 0 || request.ReadBytes != 0 || len(request.Payload) != 0 {
			return ServiceReply{}, ErrPermissions
		}
		return ServiceReply{}, object.directory.Sync(ctx)
	case SyncDirectoryCommand:
		if object.directory == nil || !s.policy.StateWriter || s.policy.ReadOnly || request.Offset != 0 || request.ReadBytes != 0 || len(request.Payload) != 0 {
			return ServiceReply{}, ErrPermissions
		}
		return ServiceReply{}, object.directory.Sync(ctx)
	case CloseDirectoryCommand:
		if object.directory == nil {
			return ServiceReply{}, ErrInvalid
		}
		err := object.directory.Close(ctx)
		if err == nil {
			delete(s.objects, request.Handle)
		}
		return ServiceReply{}, err
	case SpaceCommand:
		if object.directory == nil {
			return ServiceReply{}, ErrInvalid
		}
		space, err := object.directory.Space(ctx)
		if err != nil {
			return ServiceReply{}, err
		}
		payload, err := json.Marshal(space)
		return ServiceReply{Payload: payload}, err
	}
	if object.file == nil {
		return ServiceReply{}, ErrInvalid
	}
	switch request.Command {
	case LockSessionCommand:
		if !s.policy.StateWriter || object.mode == ReadOnly || object.name.Kind != ManifestObject || request.Offset != 0 || request.ReadBytes != 0 || len(request.Payload) != 0 {
			return ServiceReply{}, ErrPermissions
		}
		return ServiceReply{}, object.file.LockSession(ctx)
	case ReadAtCommand:
		data := make([]byte, request.ReadBytes)
		n, err := object.file.ReadAt(ctx, data, int64(request.Offset))
		if n < 0 || n > len(data) {
			return ServiceReply{}, ErrInvalid
		}
		eof := errors.Is(err, io.EOF)
		if eof {
			err = nil
		}
		return ServiceReply{Payload: data[:n], EOF: eof}, err
	case WriteAtCommand:
		if object.sealed {
			return ServiceReply{}, ErrPermissions
		}
		n, err := object.file.WriteAt(ctx, request.Payload, int64(request.Offset))
		if err != nil {
			return ServiceReply{}, err
		}
		payload, err := json.Marshal(struct{ Bytes int }{n})
		return ServiceReply{Payload: payload}, err
	case SizeCommand:
		size, err := object.file.Size(ctx)
		if err != nil {
			return ServiceReply{}, err
		}
		payload, err := json.Marshal(struct{ Bytes uint64 }{size})
		return ServiceReply{Payload: payload}, err
	case SyncCommand:
		return ServiceReply{}, object.file.Sync(ctx)
	case CloseFileCommand:
		err := object.file.Close(ctx)
		if err == nil {
			delete(s.objects, request.Handle)
		}
		return ServiceReply{}, err
	default:
		return ServiceReply{}, ErrInvalid
	}
}

func (s *IOService) executeSource(ctx context.Context, request ServiceRequest, file *LocalFile) (ServiceReply, error) {
	switch request.Command {
	case SourceMetadataCommand:
		metadata, err := file.RefreshMetadata(ctx)
		if err != nil {
			return ServiceReply{}, err
		}
		payload, err := json.Marshal(metadata)
		return ServiceReply{Payload: payload}, err
	case ReadAtCommand:
		data := make([]byte, request.ReadBytes)
		n, err := file.ReadAt(ctx, data, int64(request.Offset))
		if n < 0 || n > len(data) {
			return ServiceReply{}, ErrInvalid
		}
		eof := errors.Is(err, io.EOF)
		if eof {
			err = nil
		}
		return ServiceReply{Payload: data[:n], EOF: eof}, err
	case SizeCommand:
		size, err := file.Size(ctx)
		if err != nil {
			return ServiceReply{}, err
		}
		payload, err := json.Marshal(struct{ Bytes uint64 }{size})
		return ServiceReply{Payload: payload}, err
	case CloseFileCommand:
		err := file.Close(ctx)
		if err == nil {
			delete(s.objects, request.Handle)
		}
		return ServiceReply{}, err
	default:
		return ServiceReply{}, ErrPermissions
	}
}

type ProjectionFile interface {
	ReadAt(context.Context, []byte, int64) (int, error)
	Size(context.Context) (uint64, error)
}

func (s *IOService) ProjectionFile(handle uint64) (ProjectionFile, error) {
	object, ok := s.objects[handle]
	if !ok {
		return nil, ErrInvalid
	}
	if object.source != nil {
		return object.source, nil
	}
	if object.file != nil {
		return object.file, nil
	}
	return nil, ErrInvalid
}

func (s *IOService) File(handle uint64) (*StateFile, error) {
	object, ok := s.objects[handle]
	if !ok || object.file == nil {
		return nil, ErrInvalid
	}
	return object.file, nil
}

// StateDirectory заимствуется только тем же последовательным State handler.
// Права проверяются до разбора пользовательского пути Save.
func (s *IOService) StateDirectory(handle uint64) (*StateDir, error) {
	if s == nil || !s.policy.StateWriter || s.policy.ReadOnly {
		return nil, ErrPermissions
	}
	object, ok := s.objects[handle]
	if !ok || object.directory == nil {
		return nil, ErrInvalid
	}
	return object.directory, nil
}
