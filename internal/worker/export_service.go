package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/platform"
)

const (
	// ExportOpenCommand создаёт/переоткрывает одну scoped Bulk capability вывода.
	ExportOpenCommand = "ExportOpen"
	// ExportObjectsCommand возвращает identities/размер собственного temp.
	ExportObjectsCommand = "ExportObjects"
	// ExportReadCommand читает bounded порцию для проверки подтверждённого hash.
	ExportReadCommand = "ExportRead"
	// ExportWriteCommand пишет только в открытый temp того же operation ID.
	ExportWriteCommand = "ExportWrite"
	// ExportShrinkCommand удаляет только неподтверждённый хвост собственного temp.
	ExportShrinkCommand = "ExportShrink"
	// ExportSyncCommand закрепляет temp и private имена до записи checkpoint.
	ExportSyncCommand = "ExportSync"
	// ExportCloseTempCommand закрывает writable handle, сохраняя exclusive OS lease.
	ExportCloseTempCommand = "ExportCloseTemp"
	// ExportPublishCommand выполняет единственную no-clobber публикацию.
	ExportPublishCommand = "ExportPublish"
	// ExportPublishedCommand обследует identity/полный hash назначения либо temp.
	ExportPublishedCommand = "ExportPublished"
	// ExportSyncPublishedCommand закрепляет обследованную публикацию.
	ExportSyncPublishedCommand = "ExportSyncPublished"
	// ExportDiscardCommand удаляет только проверенных private участников, не destination.
	ExportDiscardCommand = "ExportDiscard"
	// ExportCloseCommand закрывает scoped owner; неизвестный Close сохраняет capability.
	ExportCloseCommand = "ExportClose"
)

// IsExportCommand возвращает принадлежность command экспортному протоколу,
// не выполняя I/O и не разрешая неизвестные расширения строки команды.
func IsExportCommand(command string) bool {
	switch command {
	case ExportOpenCommand, ExportObjectsCommand, ExportReadCommand, ExportWriteCommand, ExportShrinkCommand, ExportSyncCommand, ExportCloseTempCommand, ExportPublishCommand, ExportPublishedCommand, ExportSyncPublishedCommand, ExportDiscardCommand, ExportCloseCommand:
		return true
	}
	return false
}

// exportOpenArgs не содержит текста результата: только destination и evidence.
type exportOpenArgs struct {
	Destination string
	ExportID    uint64
	Expected    *platform.ExportTargetEvidence
	Publication bool
}

// exportReply передаёт bounded read либо численные доказательства операции.
type exportReply struct {
	Code        string                        `json:",omitempty"`
	Evidence    platform.ExportTargetEvidence `json:",omitempty"`
	Data        []byte                        `json:",omitempty"`
	Written     int                           `json:",omitempty"`
	Publication platform.SavePublication      `json:",omitempty"`
	Published   bool                          `json:",omitempty"`
}

// exportCapability сохраняет native owner даже после частично успешного Open.
type exportCapability struct {
	id, operation  uint64
	target         platform.NativeExportTarget
	closeAttempted bool
}

// ExportService обслуживает один Bulk экспорт; Server вызывает Handle последовательно.
// Успешный Close снимает active, неопределённый исход сохраняет capability.
type ExportService struct {
	// Role разрешает изменения только Bulk; Viewport/State не принимают команды.
	Role   Role
	next   uint64
	active *exportCapability
}

// exportStepFrame скрывает paths/текст ошибок в фиксированном коде wire ответа.
func exportStepFrame(handle uint64, reply exportReply, err error) (Frame, error) {
	if err != nil {
		switch {
		case errors.Is(err, platform.ErrExportTargetConflict):
			reply.Code = "Conflict"
		case errors.Is(err, platform.ErrSaveAsRequired):
			reply.Code = "SaveAsRequired"
		default:
			reply.Code = platform.ClassifyError(err)
		}
	}
	bytes, err := json.Marshal(reply)
	return Frame{Header: Header{Handle: handle}, Payload: bytes}, err
}

// Handle выполняет один проверенный request через gate. ctx задаёт отмену,
// request заимствован, ответ владеет metadata/≤128 КиБ чтения. Неверные роль,
// binding/команда/порция отклоняются до изменения участников экспорта.
func (s *ExportService) Handle(ctx context.Context, request Frame, gate platform.IOGate) (Frame, error) {
	if s == nil || s.Role != BulkRole {
		return Frame{}, platform.ErrPermissions
	}
	h := request.Header
	if ctx == nil || gate == nil || !IsExportCommand(h.Command) || h.OperationID == 0 || h.Offset > math.MaxInt64 || h.DocumentID != 0 || h.RootID != 0 || h.ExpectedRevision != 0 {
		return Frame{}, platform.ErrInvalid
	}
	if h.Command == ExportOpenCommand {
		if s.active != nil || s.next == math.MaxUint64 || h.Handle != 0 || h.Offset != 0 || h.ReadBytes != 0 {
			return Frame{}, platform.ErrInvalid
		}
		var args exportOpenArgs
		if decodeReply(request.Payload, &args) != nil || args.ExportID == 0 {
			return Frame{}, platform.ErrInvalid
		}
		s.next++
		capability := &exportCapability{id: s.next, operation: h.OperationID}
		s.active = capability
		target, err := platform.OpenNativeExportTarget(ctx, gate, args.Destination, args.ExportID, args.Expected, args.Publication)
		capability.target = target
		reply := exportReply{}
		if err == nil {
			if args.Publication && args.Expected != nil {
				reply.Evidence = *args.Expected
			} else {
				reply.Evidence, err = target.Objects(ctx)
			}
		}
		return exportStepFrame(capability.id, reply, err)
	}
	c := s.active
	if c == nil || c.id != h.Handle || c.operation != h.OperationID || c.closeAttempted {
		return Frame{}, platform.ErrInvalid
	}
	if h.Command != ExportReadCommand && h.ReadBytes != 0 || h.Command != ExportReadCommand && h.Command != ExportWriteCommand && h.Command != ExportShrinkCommand && h.Offset != 0 {
		return Frame{}, platform.ErrInvalid
	}
	needsEvidence := h.Command == ExportPublishCommand || h.Command == ExportPublishedCommand || h.Command == ExportDiscardCommand
	if !needsEvidence && h.Command != ExportWriteCommand && len(request.Payload) != 0 {
		return Frame{}, platform.ErrInvalid
	}
	if h.Command == ExportCloseCommand {
		c.closeAttempted = true
		var err error
		if c.target != nil {
			err = c.target.Close(ctx)
		}
		if err == nil {
			s.active = nil
		}
		return exportStepFrame(c.id, exportReply{}, err)
	}
	if c.target == nil {
		return exportStepFrame(c.id, exportReply{}, platform.ErrClosed)
	}
	var evidence platform.ExportTargetEvidence
	if needsEvidence && decodeReply(request.Payload, &evidence) != nil {
		return Frame{}, platform.ErrInvalid
	}
	reply := exportReply{}
	var err error
	switch h.Command {
	case ExportObjectsCommand:
		reply.Evidence, err = c.target.Objects(ctx)
	case ExportReadCommand:
		// JSON base64 остаётся в одном transport frame; общий объём не ограничен.
		if h.ReadBytes == 0 || h.ReadBytes > 128<<10 || h.Offset > math.MaxInt64-uint64(h.ReadBytes) {
			return Frame{}, platform.ErrInvalid
		}
		reply.Data = make([]byte, h.ReadBytes)
		var n int
		n, err = c.target.ReadAt(ctx, reply.Data, int64(h.Offset))
		reply.Data = reply.Data[:n]
		reply.Written = n
		if errors.Is(err, io.EOF) {
			err = nil
		}
	case ExportWriteCommand:
		if len(request.Payload) > MaxPayloadBytes || h.Offset > math.MaxInt64-uint64(len(request.Payload)) {
			return Frame{}, platform.ErrInvalid
		}
		reply.Written, err = c.target.WriteAt(ctx, request.Payload, int64(h.Offset))
	case ExportShrinkCommand:
		err = c.target.Shrink(ctx, h.Offset)
	case ExportSyncCommand:
		err = c.target.Sync(ctx)
	case ExportCloseTempCommand:
		err = c.target.CloseTemp(ctx)
	case ExportPublishCommand:
		reply.Publication, err = c.target.Publish(ctx, evidence)
	case ExportPublishedCommand:
		reply.Published, err = c.target.Published(ctx, evidence)
		if err == nil && reply.Published {
			reply.Evidence = evidence
		}
	case ExportSyncPublishedCommand:
		err = c.target.SyncPublished(ctx)
	case ExportDiscardCommand:
		err = c.target.DiscardOwn(ctx, evidence)
	default:
		return Frame{}, platform.ErrInvalid
	}
	return exportStepFrame(c.id, reply, err)
}
