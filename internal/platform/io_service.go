package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
)

// Command — закрытая операция файлового сервиса изолированного worker.
type Command string

const (
	// OpenSearchDirectoryCommand создаёт только readonly capability пользовательского каталога.
	OpenSearchDirectoryCommand Command = "OpenSearchDirectory"
	// ReadDirectoryCommand читает следующий bounded пакет имён, не весь каталог.
	ReadDirectoryCommand Command = "ReadDirectory"
)

// OpenSourceCommand открывает пользовательский readonly источник;
// SourceMetadataCommand повторно наблюдает metadata того же handle.
const (
	OpenSourceCommand     Command = "OpenSource"
	SourceMetadataCommand Command = "SourceMetadata"
)

// Команды private I/O: OpenRootCommand открывает корень, OpenObjectCommand —
// объект, ReadAtCommand/WriteAtCommand передают порции, SyncCommand и
// SyncDirectoryCommand подтверждают файл/имена, SizeCommand читает длину,
// CloseFileCommand/CloseDirectoryCommand закрывают, SpaceCommand/MemoryCommand
// измеряют ресурсы. Остальные команды ограничены отдельными capability.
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
	// ShrinkCacheCommand усекает только writable unsealed CacheObject, без роста.
	ShrinkCacheCommand Command = "ShrinkCache"
)

// Valid возвращает true только для известных c; неизвестная строка
// не становится операцией ОС или shell-командой.
func (c Command) Valid() bool {
	if c == OpenSourceCommand || c == SourceMetadataCommand || c == OpenSearchDirectoryCommand || c == ReadDirectoryCommand {
		return true
	}
	switch c {
	case ShrinkCacheCommand, SyncCacheDirectoryCommand, RemoveCacheCommand, LockSessionCommand, OpenRootCommand, OpenObjectCommand, ReadAtCommand, WriteAtCommand, SyncCommand, SizeCommand, CloseFileCommand, CloseDirectoryCommand, SpaceCommand, MemoryCommand, SyncDirectoryCommand:
		return true
	}
	return false
}

// ServiceRequest задаёт Command, opaque Handle, byte Offset, ReadBytes
// и Payload до 256 КиБ. Семантику payload определяет закрытая Command.
type ServiceRequest struct {
	Command        Command
	Handle, Offset uint64
	ReadBytes      uint32
	Payload        []byte
}

// ServiceReply возвращает opaque Handle открытого ресурса, ограниченный
// Payload и EOF чтения; handle при ошибке всё равно требует Close/Wait.
type ServiceReply struct {
	Handle  uint64
	Payload []byte
	EOF     bool
}

// OpenRootArgs передаёт UTF-8 Path для явного открытия источника/корня.
// Проверки ссылок, нормализации и прав выполняет платформенный адаптер.
type OpenRootArgs struct{ Path string }

// OpenObjectArgs связывает проверяемое private Name с запрошенным Mode.
type OpenObjectArgs struct {
	Name ObjectName
	Mode OpenMode
}

// serviceObject хранит ровно одну capability, её права/имя, seal и разрешение барьера cache имён.
type serviceObject struct {
	// searchDirectory не разрешает OpenObject/Write/Sync private state операций.
	searchDirectory *SearchDirectory
	source          *LocalFile
	directory       *StateDir
	file            *StateFile
	name            ObjectName
	mode            OpenMode
	sealed          bool
	// cacheNames разрешает Sync каталога для writable CacheObject/ExportObject,
	// включая повторно открытый журнал: его прежнее имя также требует барьера.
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

// SealCacheObject запрещает дальнейшую запись в writable CacheObject
// по handle сервиса s. Возвращает ErrInvalid для неверной/уже sealed
// capability; Sync должен быть подтверждён владельцем до seal.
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

// ServicePolicy ограничивает роль: ReadOnly запрещает запись, StateWriter
// разрешает защищённые state операции; Bulk получает только derived capability.
type ServicePolicy struct{ ReadOnly, StateWriter bool }

// NewIOService создаёт пустой реестр capability с policy. Возвращает
// сервис одного последовательного worker owner; goroutine-safe API не обещается.
func NewIOService(policy ServicePolicy) *IOService {
	return &IOService{objects: make(map[uint64]serviceObject), next: 1, policy: policy}
}

// decodeArgs строго разбирает один JSON payload без неизвестных полей/хвоста.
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

// keep регистрирует owner даже при частичном Open; предел 16 capability и ID без повторного использования.
func (s *IOService) keep(object serviceObject) (uint64, error) {
	if len(s.objects) >= 16 || s.next == math.MaxUint64 {
		return 0, ErrInvalid
	}
	id := s.next
	s.next++
	s.objects[id] = object
	return id, nil
}

// Execute выполняет request под ctx с обязательным gate для синхронного
// I/O. Проверяет закрытую команду, размеры/offset и role policy. Возвращает
// ServiceReply либо ошибку; ненулевой reply.Handle при ошибке остаётся
// зарегистрированным и требует подтверждённого Close либо физического Wait.
func (s *IOService) Execute(ctx context.Context, gate IOGate, request ServiceRequest) (ServiceReply, error) {
	if ctx == nil || gate == nil || !request.Command.Valid() || request.ReadBytes > 256<<10 || len(request.Payload) > 256<<10 || request.Offset > math.MaxInt64 {
		return ServiceReply{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return ServiceReply{}, err
	}
	if request.Command == OpenSearchDirectoryCommand {
		if len(s.objects) >= 16 {
			return ServiceReply{}, ErrInvalid
		}
		var args OpenRootArgs
		if err := decodeArgs(request.Payload, &args); err != nil {
			return ServiceReply{}, err
		}
		directory, err := OpenSearchDirectory(ctx, gate, args.Path)
		if directory == nil {
			return ServiceReply{}, err
		}
		id, keepError := s.keep(serviceObject{searchDirectory: directory})
		if keepError != nil {
			return ServiceReply{}, keepError
		}
		return ServiceReply{Handle: id}, err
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
	if object.searchDirectory != nil {
		switch request.Command {
		case ReadDirectoryCommand:
			if request.Offset != 0 || request.ReadBytes != 0 || len(request.Payload) != 0 {
				return ServiceReply{}, ErrInvalid
			}
			entries, eof, err := object.searchDirectory.ReadPage(ctx)
			if err != nil {
				return ServiceReply{}, err
			}
			payload, err := json.Marshal(entries)
			if len(payload) > 256<<10 {
				return ServiceReply{}, ErrInvalid
			}
			return ServiceReply{Payload: payload, EOF: eof}, err
		case CloseDirectoryCommand:
			err := object.searchDirectory.Close(ctx)
			if err == nil {
				delete(s.objects, request.Handle)
			}
			return ServiceReply{}, err
		default:
			return ServiceReply{}, ErrPermissions
		}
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
		exportRegistry := args.Name == (ObjectName{Kind: ExportObject, ID: 1, Generation: 1})
		if args.Mode == OpenOrCreate && (!s.policy.StateWriter || args.Name.Kind != ManifestObject && !exportRegistry) {
			return ServiceReply{}, ErrPermissions
		}
		if s.policy.ReadOnly && args.Mode != ReadOnly || args.Mode != ReadOnly && !s.policy.StateWriter && args.Name.Kind != CacheObject && args.Name.Kind != TemporaryObject && args.Name.Kind != ExportObject {
			return ServiceReply{}, ErrPermissions
		}
		file, err := object.directory.OpenObject(ctx, args.Name, args.Mode)
		if file == nil {
			return ServiceReply{}, err
		}
		if (args.Name.Kind == CacheObject || args.Name.Kind == ExportObject) && args.Mode != ReadOnly {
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
	case ShrinkCacheCommand:
		if s.policy.ReadOnly || object.sealed || object.mode == ReadOnly || object.name.Kind != CacheObject || request.ReadBytes != 0 || len(request.Payload) != 0 {
			return ServiceReply{}, ErrPermissions
		}
		return ServiceReply{}, object.file.Shrink(ctx, request.Offset)
	case LockSessionCommand:
		exportRegistry := object.name == (ObjectName{Kind: ExportObject, ID: 1, Generation: 1})
		if (!s.policy.StateWriter || object.name.Kind != ManifestObject) && !exportRegistry || s.policy.ReadOnly || object.mode == ReadOnly || request.Offset != 0 || request.ReadBytes != 0 || len(request.Payload) != 0 {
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

// executeSource обслуживает только readonly capability источника и удаляет её после успешного Close.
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

// ProjectionFile заимствует ReadAt(ctx, data, byte offset) и Size(ctx)
// для чтения viewport. Методы возвращают число байтов/размер и ошибку I/O;
// Close остаётся обязанностью владельца capability.
type ProjectionFile interface {
	ReadAt(context.Context, []byte, int64) (int, error)
	Size(context.Context) (uint64, error)
}

// ProjectionFile возвращает заимствованный readonly интерфейс по handle
// источника либо private файла s. Возвращает ErrInvalid для неверного handle;
// I/O gate сохраняется, lifetime заканчивается при Close capability.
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

// File возвращает заимствованный StateFile по handle s либо ErrInvalid.
// Права остаются у capability; результат нельзя удерживать после Close.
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

// WritableCacheFile возвращает только принадлежащий этому owner unsealed cache.
// handle — opaque capability; результат заимствован, file I/O сохраняет IOGate.
// Protected roots/history/WAL/export metadata никогда не подходят для XPath output.
func (s *IOService) WritableCacheFile(handle uint64) (*StateFile, error) {
	object, ok := s.objects[handle]
	if !ok || object.file == nil || object.name.Kind != CacheObject || object.mode == ReadOnly || object.sealed {
		return nil, ErrPermissions
	}
	return object.file, nil
}
