package worker

import (
	"context"
	"encoding/json"

	"git.drblez.ru/drblez/uniedit/internal/platform"
)

// RemoteSearchDirectory закрепляет readonly directory cursor за worker generation.
// Caller читает bounded страницы и закрывает capability при любом результате.
type RemoteSearchDirectory struct {
	// reference хранит owner/handle/resource fence, не локальный os.File.
	reference *remoteReference
}

// OpenSearchDirectory открывает path через Viewport worker без следования ссылкам.
// ctx содержит OperationID и задаёт отмену, resources ограничивает ресурсный fence.
// Возвращает directory либо ошибку; ненулевой результат даже с ошибкой требует
// Close/подтверждённого Wait. Контроллер не выполняет файловые операции сам.
func (p *Pool) OpenSearchDirectory(ctx context.Context, path string, resources []ResourceKey) (*RemoteSearchDirectory, error) {
	id, err := operationID(ctx)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(platform.OpenRootArgs{Path: path})
	if err != nil {
		return nil, ErrProtocol
	}
	ticket, err := p.Submit(ctx, ViewportRole, resources, Frame{Header: Header{Kind: StartMessage, OperationID: id, Command: string(platform.OpenSearchDirectoryCommand)}, Payload: payload})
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
	return &RemoteSearchDirectory{reference: &remoteReference{pool: p, worker: ticket.WorkerID, generation: ticket.Generation, handle: result.Frame.Header.Handle, resources: append([]ResourceKey(nil), resources...)}}, err
}

// ReadPage возвращает до 64 original имён и eof через controlled worker.
// ctx управляет отменой/I/O deadline; байты имён не преобразуются в UTF-8 молча.
// Возвращает protocol/worker ошибку вместо усечённого или бесконечного пустого пакета.
func (d *RemoteSearchDirectory) ReadPage(ctx context.Context) ([]platform.DirectoryEntry, bool, error) {
	if d == nil || d.reference == nil || ctx == nil {
		return nil, false, ErrProtocol
	}
	d.reference.mu.Lock()
	defer d.reference.mu.Unlock()
	result, err := d.reference.call(ctx, platform.ReadDirectoryCommand, nil, 0, 0)
	if err != nil {
		return nil, false, err
	}
	var entries []platform.DirectoryEntry
	if err = decodeReply(result.Frame.Payload, &entries); err != nil || len(entries) > 64 || len(entries) == 0 && !result.Frame.Header.EOF {
		return nil, false, ErrProtocol
	}
	for _, entry := range entries {
		if len(entry.Name) == 0 {
			return nil, false, ErrProtocol
		}
		switch entry.Kind {
		case "File", "Directory", "Link", "Other":
		default:
			return nil, false, ErrProtocol
		}
	}
	return entries, result.Frame.Header.EOF, nil
}

// Close освобождает cursor в пределах ctx и возвращает установленный Close исход.
// Повтор не повторяет OS Close; после owner Wait поздний handle не применяется.
func (d *RemoteSearchDirectory) Close(ctx context.Context) error {
	if d == nil || d.reference == nil {
		return ErrProtocol
	}
	return d.reference.close(ctx, platform.CloseDirectoryCommand)
}
