package worker

import (
	"context"
	"encoding/json"
	"sort"

	"git.drblez.ru/drblez/uniedit/internal/highlight"
)

// LexBaselineCommand запрашивает один worker-owned Lex/Fold pass с frozen key.
const LexBaselineCommand = "LexBaseline"

// RunLexBaseline вызывается владельцем фоновой операции. Все пять descriptors
// закреплены за тем же Bulk generation; Root/WAL State worker не участвует.
// Успешный результат содержит durable immutable cache, но ещё не публикует Ready.
func (p *Pool) RunLexBaseline(ctx context.Context, documentID uint64, request highlight.BaselineRequest, sourceHash [32]byte, files [5]*RemoteFile) (highlight.BaselineReply, error) {
	id, err := operationID(ctx)
	if err != nil || id != request.OperationID || documentID == 0 || request.Validate() != nil || sourceHash == ([32]byte{}) {
		return highlight.BaselineReply{}, ErrProtocol
	}
	references := make([]*remoteReference, 0, 5)
	seen := make(map[uint64]bool, 5)
	for _, file := range files {
		if file == nil || file.reference == nil {
			return highlight.BaselineReply{}, ErrProtocol
		}
		ref := file.reference
		if ref.pool != p || ref.worker != 1 || seen[ref.handle] {
			return highlight.BaselineReply{}, ErrProtocol
		}
		seen[ref.handle] = true
		references = append(references, ref)
	}
	sort.Slice(references, func(i, j int) bool { return references[i].handle < references[j].handle })
	for _, ref := range references {
		ref.mu.Lock()
	}
	defer func() {
		for index := len(references) - 1; index >= 0; index-- {
			references[index].mu.Unlock()
		}
	}()
	generation := files[0].reference.generation
	args := highlight.BaselineJob{Request: request, SourceSHA256: sourceHash}
	var resources []ResourceKey
	for index, file := range files {
		ref := file.reference
		if ref.closed || ref.closeAttempted || ref.generation != generation || p.ownerExited(ref.worker, generation) || (index == 0 && file.writable) || (index > 0 && !file.writable) {
			return highlight.BaselineReply{}, ErrProtocol
		}
		args.Streams[index] = ref.handle
		resources = append(resources, ref.resources...)
	}
	payload, err := json.Marshal(args)
	if err != nil {
		return highlight.BaselineReply{}, ErrProtocol
	}
	ticket, err := p.SubmitTo(ctx, 1, generation, resources, Frame{Header: Header{Kind: StartMessage, OperationID: id, DocumentID: documentID, RootID: uint64(request.Key.RootID), ExpectedRevision: uint64(request.Key.Revision), Command: LexBaselineCommand}, Payload: payload})
	if err != nil {
		return highlight.BaselineReply{}, err
	}
	result, err := awaitCall(ctx, ticket.Future)
	if err != nil {
		return highlight.BaselineReply{}, err
	}
	var reply highlight.BaselineReply
	if decodeReply(result.Frame.Payload, &reply) != nil || reply.Manifest.Validate() != nil || reply.Manifest.Key != request.Key || reply.Manifest.GenerationID != request.GenerationID ||
		reply.Result.OperationID != id || reply.Result.GenerationID != request.GenerationID || reply.Result.StyleBytes != request.SourceBytes || reply.Result.StateBytes != reply.Result.FoldBytes ||
		reply.Result.Lines == 0 || reply.Result.PeakCacheBytes > request.CacheBytes {
		return highlight.BaselineReply{}, ErrProtocol
	}
	for index := 1; index < len(files); index++ {
		files[index].writable = false
	}
	return reply, nil
}
