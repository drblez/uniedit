package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/platform"
)

// exportStepError содержит только фиксированный code и operation, без destination.
type exportStepError struct {
	code      string
	operation uint64
}

// Error возвращает безопасный Bulk Export code и числовой operation ID.
// Параметров нет, текст destination/запроса/ошибки OS в строку не включается.
func (e *exportStepError) Error() string {
	return fmt.Sprintf("Bulk Export: %s (ID %d)", e.code, e.operation)
}

// Unwrap сохраняет причины для решения об отмене/ресурсах/обследовании.
func (e *exportStepError) Unwrap() error {
	if e.code == "Conflict" {
		return platform.ErrExportTargetConflict
	}
	return (&saveStepError{code: e.code, operation: e.operation}).Unwrap()
}

// RemoteExportTarget — capability одного Bulk generation/operation. Все файловые
// действия выполняет worker; Close не удаляет собственный partial вывод.
type RemoteExportTarget struct {
	reference      *remoteReference
	operation      uint64
	closeAttempted bool
	closeError     error
	// opened запрещает использовать частично открытый owner иначе чем для Close.
	opened bool
}

// OpenExportTarget открывает вывод destination с exportID в Bulk worker.
// ctx содержит operation ID; expected=nil создаёт участников, иначе задаёт resume.
// publication разрешает обследование Publishing/Published. Возвращает owner либо
// ошибку; ненулевой owner нужно Close даже вместе с ошибкой. Caller предварительно
// допускает память и удерживает AcquireBulk до завершения/Close/Wait.
func (p *Pool) OpenExportTarget(ctx context.Context, destination string, exportID uint64, expected *platform.ExportTargetEvidence, publication bool) (*RemoteExportTarget, error) {
	id, err := operationID(ctx)
	if err != nil || exportID == 0 {
		return nil, ErrProtocol
	}
	payload, err := json.Marshal(exportOpenArgs{Destination: destination, ExportID: exportID, Expected: expected, Publication: publication})
	if err != nil || len(payload) > MaxPayloadBytes {
		return nil, ErrProtocol
	}
	resources := []ResourceKey{{Generation: exportID}}
	if expected != nil {
		resources[0] = ResourceKey{Known: true, VolumeID: expected.Directory.VolumeID, Generation: exportID}
	}
	ticket, err := p.Submit(ctx, BulkRole, resources, Frame{Header: Header{Kind: StartMessage, OperationID: id, Command: ExportOpenCommand}, Payload: payload})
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
	owner := &RemoteExportTarget{reference: &remoteReference{pool: p, worker: ticket.WorkerID, generation: ticket.Generation, handle: result.Frame.Header.Handle, resources: resources}, operation: id}
	if err != nil {
		return owner, err
	}
	reply, err := decodeExportStep(result, owner.reference.handle, id)
	if err != nil {
		return owner, err
	}
	if !validExportEvidence(reply.Evidence) {
		return owner, ErrProtocol
	}
	owner.reference.resources = []ResourceKey{{Known: true, VolumeID: reply.Evidence.Directory.VolumeID, Generation: exportID}}
	owner.opened = true
	return owner, nil
}

// validExportEvidence проверяет identities/естественный диапазон до использования.
func validExportEvidence(e platform.ExportTargetEvidence) bool {
	return e.Directory.Validate() == nil && e.TransactionDirectory.Validate() == nil && e.Temp.Validate() == nil && e.Bytes <= math.MaxInt64 && e.Directory.System == e.Temp.System && e.Directory.System == e.TransactionDirectory.System && e.Directory.VolumeID == e.Temp.VolumeID && e.Directory.VolumeID == e.TransactionDirectory.VolumeID
}

// decodeExportStep сохраняет только фиксированные ошибки и проверенный bounded DTO.
func decodeExportStep(result CallResult, handle, operation uint64) (exportReply, error) {
	var reply exportReply
	if result.Frame.Header.Handle != handle || decodeReply(result.Frame.Payload, &reply) != nil || reply.Written < 0 || reply.Written > MaxPayloadBytes || len(reply.Data) > 128<<10 || reply.Publication > platform.SavePublished {
		return reply, ErrProtocol
	}
	if reply.Code != "" {
		if reply.Code != "Conflict" && reply.Code != "SaveAsRequired" && !validWorkerCode(reply.Code) {
			return reply, ErrProtocol
		}
		return reply, &exportStepError{code: reply.Code, operation: operation}
	}
	return reply, nil
}

// call требует тот же operation ID; caller удерживает reference.mu.
func (s *RemoteExportTarget) call(ctx context.Context, command string, payload []byte, offset uint64, length uint32) (exportReply, error) {
	if s == nil || s.reference == nil || s.closeAttempted || !s.opened && command != ExportCloseCommand || offset > math.MaxInt64 || len(payload) > MaxPayloadBytes {
		return exportReply{}, ErrProtocol
	}
	id, err := operationID(ctx)
	if err != nil || id != s.operation {
		return exportReply{}, ErrProtocol
	}
	result, err := s.reference.call(ctx, platform.Command(command), payload, offset, length)
	if err != nil {
		reply := exportReply{Publication: platform.SavePublicationUnknown}
		if command == ExportPublishCommand && result.IO.PublicationConfirmed {
			reply.Publication = platform.SavePublished
		}
		return reply, err
	}
	return decodeExportStep(result, s.reference.handle, s.operation)
}

// Objects возвращает проверенные текущие identities/size через worker; ctx задаёт срок.
// Неверный DTO не становится разрешением записи или усечения.
func (s *RemoteExportTarget) Objects(ctx context.Context) (platform.ExportTargetEvidence, error) {
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	reply, err := s.call(ctx, ExportObjectsCommand, nil, 0, 0)
	if err == nil && !validExportEvidence(reply.Evidence) {
		err = ErrProtocol
	}
	return reply.Evidence, err
}

// ReadAt заполняет data порциями ≤128 КиБ без изменения файловой позиции.
// ctx задаёт отмену; offset≥0, весь запрос≤256 КиБ. Возвращает bytes/EOF/ошибку.
func (s *RemoteExportTarget) ReadAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if offset < 0 || len(data) > MaxPayloadBytes || uint64(len(data)) > uint64(math.MaxInt64-offset) {
		return 0, ErrProtocol
	}
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	if len(data) == 0 {
		return 0, ctx.Err()
	}
	total := 0
	for total < len(data) {
		count := min(len(data)-total, 128<<10)
		reply, err := s.call(ctx, ExportReadCommand, nil, uint64(offset)+uint64(total), uint32(count))
		if err != nil {
			return total, err
		}
		if reply.Written != len(reply.Data) || reply.Written > count {
			return total, ErrProtocol
		}
		copy(data[total:], reply.Data)
		total += reply.Written
		if reply.Written < count {
			return total, io.EOF
		}
	}
	return total, nil
}

// WriteAt заимствует data≤256 КиБ до ответа; offset≥0. Возвращает bytes/ошибку,
// включая short write без ложного подтверждения полного output chunk.
func (s *RemoteExportTarget) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	if offset < 0 || len(data) > MaxPayloadBytes || uint64(len(data)) > uint64(math.MaxInt64-offset) {
		return 0, ErrProtocol
	}
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	reply, err := s.call(ctx, ExportWriteCommand, data, uint64(offset), 0)
	if reply.Written > len(data) {
		return 0, ErrProtocol
	}
	return reply.Written, err
}

// Shrink уменьшает только собственный temp до length bytes; ctx ограничивает вызов.
// Платформа запрещает рост и проверяет имя/inode до Ftruncate.
func (s *RemoteExportTarget) Shrink(ctx context.Context, length uint64) error {
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	_, err := s.call(ctx, ExportShrinkCommand, nil, length, 0)
	return err
}

// Sync закрепляет temp и каталог через worker в пределах ctx; возвращает ошибку
// барьера, которая не подтверждает checkpoint.
func (s *RemoteExportTarget) Sync(ctx context.Context) error {
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	_, err := s.call(ctx, ExportSyncCommand, nil, 0, 0)
	return err
}

// CloseTemp закрывает writable handle в пределах ctx, сохраняя файл/OS lease.
// Возвращает ошибку Close; ownership не снимается одним истечением контекста.
func (s *RemoteExportTarget) CloseTemp(ctx context.Context) error {
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	_, err := s.call(ctx, ExportCloseTempCommand, nil, 0, 0)
	return err
}

// withEvidence передаёт identities/full hash без текста вывода; caller держит mu.
func (s *RemoteExportTarget) withEvidence(ctx context.Context, command string, evidence platform.ExportTargetEvidence) (exportReply, error) {
	bytes, err := json.Marshal(evidence)
	if err != nil || !validExportEvidence(evidence) {
		return exportReply{}, ErrProtocol
	}
	return s.call(ctx, command, bytes, 0, 0)
}

// Publish выполняет no-clobber с доказательствами evidence. ctx ограничивает
// файловый шаг; возвращает установленный/неизвестный физический исход и ошибку.
func (s *RemoteExportTarget) Publish(ctx context.Context, evidence platform.ExportTargetEvidence) (platform.SavePublication, error) {
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	reply, err := s.withEvidence(ctx, ExportPublishCommand, evidence)
	return reply.Publication, err
}

// Published проверяет полный опубликованный файл либо сохранный temp при его отсутствии.
// ctx задаёт отмену; конфликт/неопределённость не подменяются false,nil.
func (s *RemoteExportTarget) Published(ctx context.Context, evidence platform.ExportTargetEvidence) (bool, error) {
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	reply, err := s.withEvidence(ctx, ExportPublishedCommand, evidence)
	return reply.Published, err
}

// SyncPublished подтверждает durable результат после Publish/Published через worker.
// ctx ограничивает I/O; возвращает ошибку барьера, не подменяя её успехом Publish.
func (s *RemoteExportTarget) SyncPublished(ctx context.Context) error {
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	_, err := s.call(ctx, ExportSyncPublishedCommand, nil, 0, 0)
	return err
}

// DiscardOwn удаляет только private участников evidence; destination сохраняется.
// ctx задаёт сроки, поздний I/O до Wait не очищается этой командой.
func (s *RemoteExportTarget) DiscardOwn(ctx context.Context, evidence platform.ExportTargetEvidence) error {
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	_, err := s.withEvidence(ctx, ExportDiscardCommand, evidence)
	return err
}

// Close подтверждает освобождение capability без удаления файлов. ctx ограничивает
// drain; повтор возвращает прежний исход, ошибка сохраняет ownership до Wait.
func (s *RemoteExportTarget) Close(ctx context.Context) error {
	if s == nil || s.reference == nil {
		return nil
	}
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	if s.closeAttempted {
		return s.closeError
	}
	_, err := s.call(ctx, ExportCloseCommand, nil, 0, 0)
	s.closeAttempted, s.closeError = true, err
	if err == nil {
		s.reference.closed = true
	}
	return err
}

// Quiescent проверяет текущий generation, отсутствие активного/неизвестного I/O
// и успешное владение OS lease. Файлового I/O нет; false запрещает truncate/cleanup.
func (s *RemoteExportTarget) Quiescent() bool {
	if s == nil || s.reference == nil {
		return false
	}
	s.reference.mu.Lock()
	defer s.reference.mu.Unlock()
	if !s.opened || s.closeAttempted || s.reference.pool.ownerExited(s.reference.worker, s.reference.generation) {
		return false
	}
	state := s.reference.pool.Snapshots()[s.reference.worker-1]
	return state.Alive && state.Ready && !state.Stalled && state.IO.Phase == CompletedPhase && !state.IO.Active && !state.IO.ResourceBlocked
}
