package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

type saveStepError struct {
	code      string
	operation uint64
}

func (e *saveStepError) Error() string {
	return fmt.Sprintf("State Save: %s (ID %d)", e.code, e.operation)
}
func (e *saveStepError) Unwrap() error {
	switch e.code {
	case "Conflict":
		return platform.ErrSaveConflict
	case "SaveAsRequired":
		return platform.ErrSaveAsRequired
	case "Cancelled":
		return context.Canceled
	case "TimeLimit":
		return context.DeadlineExceeded
	case "NoSpace":
		return platform.ErrDiskSpace
	case "AccessDenied":
		return platform.ErrPermissions
	}
	return nil
}

// RemoteSave владеет capability одного State generation. Caller сохраняет её
// вместе со snapshot до Close/Wait; ни Cancel, ни Close не удаляют участников.
type RemoteSave struct {
	mu                              sync.Mutex
	reference                       *remoteReference
	operation                       uint64
	options                         platform.SaveOptions
	createAttempted, closeAttempted bool
	closeError                      error
	// version хранит только подтверждённую durable publication metadata.
	version source.SourceVersion
}
type remoteSaveTemp struct{ owner *RemoteSave }

func (d *RemoteDirectory) BeginSave(ctx context.Context, destination string, name platform.ObjectName, binding session.SaveBinding) (*RemoteSave, error) {
	if d == nil || d.reference == nil || d.reference.worker != 4 || name.Validate() != nil || name.Kind != platform.SaveObject || binding.Validate() != nil || name.Generation != binding.RecoveryGeneration {
		return nil, ErrProtocol
	}
	id, err := operationID(ctx)
	if err != nil || name.ID != id {
		return nil, ErrProtocol
	}
	d.reference.mu.Lock()
	defer d.reference.mu.Unlock()
	ref := d.reference
	if ref.closed || ref.closeAttempted || ref.pool.ownerExited(ref.worker, ref.generation) {
		return nil, platform.ErrClosed
	}
	args := saveOpenArgs{Directory: ref.handle, Destination: destination, Manifest: name, Binding: binding}
	payload, err := json.Marshal(args)
	if err != nil || len(payload) > MaxPayloadBytes {
		return nil, ErrProtocol
	}
	resources := append([]ResourceKey(nil), ref.resources...)
	// Неизвестный том нового назначения блокирует все файловые ресурсы при
	// неизвестном исходе. Existing дополнительно закрепляет известный том source.
	key := ResourceKey{Generation: 1}
	if binding.Options.Existing {
		key.VolumeID, key.Known = binding.Options.Expected.Identity.VolumeID, true
	}
	resources = append(resources, key)
	ticket, err := ref.pool.SubmitTo(ctx, ref.worker, ref.generation, resources, Frame{Header: Header{Kind: StartMessage, OperationID: id, Command: SaveOpenCommand, DocumentID: uint64(binding.Document.ID), RootID: uint64(binding.Document.RootID), ExpectedRevision: uint64(binding.Document.Revision)}, Payload: payload})
	if err != nil {
		return nil, err
	}
	result, err := awaitCall(ctx, ticket.Future)
	if result.Frame.Header.Handle == 0 {
		if err != nil {
			return nil, err
		}
		_, stepError := decodeSaveStep(result, 0, id)
		if stepError == nil {
			stepError = ErrProtocol
		}
		return nil, stepError
	}
	owner := &RemoteSave{reference: &remoteReference{pool: ref.pool, worker: ref.worker, generation: ref.generation, handle: result.Frame.Header.Handle, resources: resources}, operation: id, options: binding.Options}
	if err != nil {
		return owner, err
	}
	_, err = decodeSaveStep(result, owner.reference.handle, id)
	return owner, err
}

func decodeSaveStep(result CallResult, handle, operation uint64) (saveStepReply, error) {
	var reply saveStepReply
	if result.Frame.Header.Handle != handle || decodeReply(result.Frame.Payload, &reply) != nil || reply.Publication > platform.SavePublished || reply.Written < 0 || reply.Written > MaxPayloadBytes {
		return reply, ErrProtocol
	}
	if reply.Version != (source.SourceVersion{}) && (reply.Version.Validate() != nil || !reply.Version.HasFullHash) {
		return reply, ErrProtocol
	}
	if reply.Code != "" {
		if reply.Code != "Conflict" && reply.Code != "SaveAsRequired" && !validWorkerCode(reply.Code) {
			return reply, ErrProtocol
		}
		return reply, &saveStepError{reply.Code, operation}
	}
	return reply, nil
}

func (s *RemoteSave) call(ctx context.Context, command string, payload []byte, offset uint64) (saveStepReply, error) {
	if s == nil || s.reference == nil || s.closeAttempted || offset > math.MaxInt64 || len(payload) > MaxPayloadBytes {
		return saveStepReply{}, ErrProtocol
	}
	id, err := operationID(ctx)
	if err != nil || id != s.operation {
		return saveStepReply{}, ErrProtocol
	}
	result, err := s.reference.call(ctx, platform.Command(command), payload, offset, 0)
	if err != nil {
		publication := platform.SavePublicationUnknown
		if command == SavePublishCommand && result.IO.PublicationConfirmed {
			publication = platform.SavePublished
		}
		return saveStepReply{Publication: publication}, err
	}
	return decodeSaveStep(result, s.reference.handle, s.operation)
}
func (s *RemoteSave) CreateTemp(ctx context.Context) (platform.SaveTemp, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.createAttempted {
		return nil, platform.ErrInvalid
	}
	s.createAttempted = true
	_, err := s.call(ctx, SaveCreateCommand, nil, 0)
	if err != nil {
		return nil, err
	}
	return &remoteSaveTemp{owner: s}, nil
}
func (t *remoteSaveTemp) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	s := t.owner
	s.mu.Lock()
	defer s.mu.Unlock()
	if offset < 0 || len(data) == 0 {
		return 0, platform.ErrInvalid
	}
	reply, err := s.call(ctx, SaveWriteCommand, data, uint64(offset))
	if reply.Written > len(data) {
		return 0, ErrProtocol
	}
	if err == nil && reply.Written != len(data) {
		err = io.ErrShortWrite
	}
	return reply.Written, err
}
func (t *remoteSaveTemp) Sync(ctx context.Context) error {
	s := t.owner
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.call(ctx, SaveTempSyncCommand, nil, 0)
	return err
}
func (t *remoteSaveTemp) Close(ctx context.Context) error {
	s := t.owner
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.call(ctx, SaveTempCloseCommand, nil, 0)
	return err
}
func (s *RemoteSave) RecordStage(ctx context.Context, stage platform.SaveStage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	payload, err := json.Marshal(saveStepArgs{Stage: stage})
	if err != nil {
		return err
	}
	reply, err := s.call(ctx, SaveStageCommand, payload, 0)
	if err == nil && stage == platform.SaveDurable {
		if reply.Version.Validate() != nil || !reply.Version.HasFullHash {
			return ErrProtocol
		}
		s.version = reply.Version
	}
	return err
}

// PublishedVersion возвращает (version, true) после подтверждения durable stage
// worker. При отсутствии такого ответа возвращает нулевую version и false.
// Возврат не выполняет I/O и не заменяет сверку внешней версии перед новым Save.
func (s *RemoteSave) PublishedVersion() (source.SourceVersion, bool) {
	if s == nil {
		return source.SourceVersion{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.version.Validate() != nil {
		return source.SourceVersion{}, false
	}
	return s.version, true
}
func (s *RemoteSave) withOptions(ctx context.Context, command string, options platform.SaveOptions) (saveStepReply, error) {
	if options != s.options {
		return saveStepReply{Publication: platform.SaveNotPublished}, platform.ErrInvalid
	}
	return s.call(ctx, command, nil, 0)
}
func (s *RemoteSave) CheckDestination(ctx context.Context, options platform.SaveOptions) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.withOptions(ctx, SaveCheckCommand, options)
	return err
}
func (s *RemoteSave) ArmPublication(ctx context.Context, options platform.SaveOptions) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.withOptions(ctx, SaveArmCommand, options)
	return err
}
func (s *RemoteSave) Publish(ctx context.Context, options platform.SaveOptions) (platform.SavePublication, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reply, err := s.withOptions(ctx, SavePublishCommand, options)
	return reply.Publication, err
}
func (s *RemoteSave) VerifyPublished(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.call(ctx, SaveVerifyCommand, nil, 0)
	return err
}
func (s *RemoteSave) SyncPublication(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.call(ctx, SaveSyncCommand, nil, 0)
	return err
}
func (s *RemoteSave) Close(ctx context.Context) error {
	if s == nil {
		return platform.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closeAttempted {
		return s.closeError
	}
	if ctx == nil {
		return ErrProtocol
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if id, err := operationID(ctx); err != nil || id != s.operation {
		return ErrProtocol
	}
	_, err := s.call(ctx, SaveCloseCommand, nil, 0)
	if err == ErrBusy {
		return err // Очередь отказала до принятия запроса, Close ещё не выдавался.
	}
	s.closeAttempted = true
	s.closeError = err
	if err == nil {
		s.reference.closed = true
	}
	return err
}
