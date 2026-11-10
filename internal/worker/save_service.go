package worker

import (
	"context"
	"encoding/json"
	"errors"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// SaveOpenCommand создаёт scoped State capability, SaveCreateCommand temp;
// SaveWriteCommand дописывает порцию, SaveTempSyncCommand/SaveTempCloseCommand
// подтверждают её I/O; SaveStageCommand журналирует фазу. SaveCheckCommand
// проверяет назначение, SaveArmCommand готовит backup, SavePublishCommand
// меняет имя, SaveVerifyCommand проверяет результат, SaveSyncCommand закрепляет
// публикацию, SaveCloseCommand закрывает owner без удаления участников.
const (
	SaveOpenCommand      = "SaveOpen"
	SaveCreateCommand    = "SaveCreate"
	SaveWriteCommand     = "SaveWrite"
	SaveTempSyncCommand  = "SaveTempSync"
	SaveTempCloseCommand = "SaveTempClose"
	SaveStageCommand     = "SaveStage"
	SaveCheckCommand     = "SaveCheck"
	SaveArmCommand       = "SaveArm"
	SavePublishCommand   = "SavePublish"
	SaveVerifyCommand    = "SaveVerify"
	SaveSyncCommand      = "SaveSync"
	SaveCloseCommand     = "SaveClose"
)

// IsSaveCommand принимает command и сообщает, входит ли он в закрытые Save RPC.
// Не разбирает payload и не разрешает права State: их проверяет Handle.
func IsSaveCommand(command string) bool {
	switch command {
	case SaveOpenCommand, SaveCreateCommand, SaveWriteCommand, SaveTempSyncCommand, SaveTempCloseCommand, SaveStageCommand, SaveCheckCommand, SaveArmCommand, SavePublishCommand, SaveVerifyCommand, SaveSyncCommand, SaveCloseCommand:
		return true
	}
	return false
}

// saveOpenArgs связывает Directory capability и Destination с private Manifest
// и immutable Binding документа/истории одной save операции.
type saveOpenArgs struct {
	Directory   uint64
	Destination string
	Manifest    platform.ObjectName
	Binding     session.SaveBinding
}

// saveStepArgs передаёт одну проверяемую Stage durable save journal.
type saveStepArgs struct{ Stage platform.SaveStage }

// saveStepReply разделяет безопасный Code, фактическую Publication, Written
// число bytes и Version лишь подтверждённого durable результата.
type saveStepReply struct {
	Code        string
	Publication platform.SavePublication
	Written     int
	// Version передаётся только после durable stage, без пользовательского пути.
	Version source.SourceVersion
}

// saveCapability удерживает id/operation, backend, manifest/temp и options
// одного State owner; closeAttempted запрещает повтор неизвестного Close.
type saveCapability struct {
	id, operation  uint64
	backend        platform.NativeSave
	manifest       *platform.StateFile
	temp           platform.SaveTemp
	options        platform.SaveOptions
	closeAttempted bool
}

// SaveService принадлежит единственному файловому actor State worker. Одна
// активная capability удерживает все участники до Close/выхода процесса. Mutex
// не нужен: Server никогда не выполняет два handler одновременно.
type SaveService struct {
	Role   Role
	IO     *platform.IOService
	next   uint64
	active *saveCapability
}

// saveReply кодирует безопасный исход/публикацию/bytes без наблюдаемой durable версии.
func saveReply(capability uint64, publication platform.SavePublication, n int, err error) (Frame, error) {
	return saveReplyVersion(capability, publication, n, err, source.SourceVersion{})
}

// saveReplyVersion сохраняет наблюдаемую version отдельно от кода отказа.
func saveReplyVersion(capability uint64, publication platform.SavePublication, n int, err error, version source.SourceVersion) (Frame, error) {
	reply := saveStepReply{Publication: publication, Written: n}
	reply.Version = version
	if err != nil {
		switch {
		case errors.Is(err, platform.ErrSaveConflict):
			reply.Code = "Conflict"
		case errors.Is(err, platform.ErrSaveAsRequired):
			reply.Code = "SaveAsRequired"
		default:
			reply.Code = platform.ClassifyError(err)
		}
	}
	data, err := json.Marshal(reply)
	return Frame{Header: Header{Handle: capability}, Payload: data}, err
}

// Handle принимает ctx одного State запроса, request с checked operation/
// capability/binding и gate разрешений syscall. Возвращает Frame с отдельными
// Code/Publication/Written/Version либо ошибку протокола/доступа/сериализации.
// Частично открытая capability сохраняется active для Close/Wait даже при
// ошибке; исходная причина не передаётся как текст. Не создаёт фоновых owners.
func (s *SaveService) Handle(ctx context.Context, request Frame, gate platform.IOGate) (Frame, error) {
	if s == nil || s.Role != StateRole || s.IO == nil {
		return Frame{}, platform.ErrPermissions
	}
	if ctx == nil || gate == nil || !IsSaveCommand(request.Header.Command) || request.Header.OperationID == 0 || request.Header.ReadBytes != 0 || request.Header.Offset > math.MaxInt64 {
		return Frame{}, platform.ErrInvalid
	}
	if request.Header.Command == SaveOpenCommand {
		if s.active != nil || s.next == math.MaxUint64 || request.Header.Handle != 0 || request.Header.Offset != 0 {
			return Frame{}, platform.ErrInvalid
		}
		var args saveOpenArgs
		if decodeReply(request.Payload, &args) != nil || args.Binding.Validate() != nil || args.Manifest.Kind != platform.SaveObject || args.Manifest.ID != request.Header.OperationID || args.Manifest.Generation != args.Binding.RecoveryGeneration || uint64(args.Binding.Document.ID) != request.Header.DocumentID || uint64(args.Binding.Document.RootID) != request.Header.RootID || uint64(args.Binding.Document.Revision) != request.Header.ExpectedRevision {
			return Frame{}, platform.ErrInvalid
		}
		dir, err := s.IO.StateDirectory(args.Directory)
		if err != nil {
			return Frame{}, err
		}
		manifest, err := dir.OpenObject(ctx, args.Manifest, platform.CreateNew)
		if manifest == nil {
			return saveReply(0, platform.SaveNotPublished, 0, err)
		}
		s.next++
		c := &saveCapability{id: s.next, operation: request.Header.OperationID, manifest: manifest, options: args.Binding.Options}
		s.active = c // В том числе после потерянного результата Open/Sync.
		if err != nil {
			return saveReply(c.id, platform.SaveNotPublished, 0, err)
		}
		journal, err := session.CreateSaveJournal(ctx, manifest, c.operation, args.Binding, dir.Sync)
		if err == nil {
			c.backend, err = platform.OpenNativeSave(ctx, gate, args.Destination, c.operation, journal)
		}
		return saveReply(c.id, platform.SaveNotPublished, 0, err)
	}
	c := s.active
	if c == nil || c.id != request.Header.Handle || c.operation != request.Header.OperationID || c.closeAttempted {
		return Frame{}, platform.ErrInvalid
	}
	command := request.Header.Command
	if command != SaveWriteCommand && request.Header.Offset != 0 || command != SaveStageCommand && command != SaveWriteCommand && len(request.Payload) != 0 {
		return Frame{}, platform.ErrInvalid
	}
	if command == SaveCloseCommand {
		c.closeAttempted = true
		var failure error
		if c.backend != nil {
			failure = c.backend.Close(ctx)
		}
		failure = errors.Join(failure, c.manifest.Close(ctx))
		if failure == nil {
			s.active = nil
		}
		return saveReply(c.id, platform.SavePublicationUnknown, 0, failure)
	}
	if c.backend == nil {
		return Frame{}, platform.ErrInvalid
	}
	publication, written := platform.SavePublicationUnknown, 0
	var err error
	switch command {
	case SaveCreateCommand:
		if c.temp != nil {
			return Frame{}, platform.ErrInvalid
		}
		c.temp, err = c.backend.CreateTemp(ctx)
	case SaveWriteCommand:
		if c.temp == nil || len(request.Payload) == 0 {
			return Frame{}, platform.ErrInvalid
		}
		written, err = c.temp.WriteAt(ctx, request.Payload, int64(request.Header.Offset))
	case SaveTempSyncCommand, SaveTempCloseCommand:
		if c.temp == nil {
			return Frame{}, platform.ErrInvalid
		}
		if command == SaveTempSyncCommand {
			err = c.temp.Sync(ctx)
		} else {
			err = c.temp.Close(ctx)
		}
	case SaveStageCommand:
		var args saveStepArgs
		if decodeReply(request.Payload, &args) != nil {
			return Frame{}, platform.ErrInvalid
		}
		err = c.backend.RecordStage(ctx, args.Stage)
	case SaveCheckCommand:
		err = c.backend.CheckDestination(ctx, c.options)
	case SaveArmCommand:
		err = c.backend.ArmPublication(ctx, c.options)
	case SavePublishCommand:
		publication, err = c.backend.Publish(ctx, c.options)
	case SaveVerifyCommand:
		err = c.backend.VerifyPublished(ctx)
	case SaveSyncCommand:
		err = c.backend.SyncPublication(ctx)
	default:
		return Frame{}, platform.ErrInvalid
	}
	// Даже при ошибке Publish Completed несёт установленную publication evidence.
	// Failed frame server удалил бы payload и потерял эту часть результата.
	var version source.SourceVersion
	if err == nil {
		version, _ = c.backend.PublishedVersion()
	}
	return saveReplyVersion(c.id, publication, written, err, version)
}
