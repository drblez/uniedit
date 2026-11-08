package highlight

import "math"

// Чистые Go DTO общего worker protocol. Контроллер GUI не линкует Lexilla;
// C ABI импортируется только в cmd/uniedit-worker.
type BaselineRequest struct {
	OperationID, GenerationID uint64
	Key                       LexKey
	SourceBytes, CacheBytes   uint64
	PageBytes                 uint32
}

func (r BaselineRequest) Validate() error {
	if r.OperationID == 0 || r.GenerationID == 0 || r.Key.Validate() != nil || r.SourceBytes > math.MaxInt64 || r.PageBytes == 0 || r.PageBytes > 64<<10 ||
		r.CacheBytes > 32<<20 || r.CacheBytes < 128*1024+4*(uint64(r.PageBytes)+512) || (r.Key.Language != JSON && r.Key.Language != XML) {
		return ErrInvalid
	}
	return nil
}

type BaselineResult struct {
	OperationID, GenerationID, Lines, StyleBytes, StateBytes, FoldBytes, PeakCacheBytes uint64
}
type BaselineJob struct {
	Request      BaselineRequest
	Streams      [5]uint64
	SourceSHA256 [32]byte
}
type BaselineReply struct {
	Result   BaselineResult
	Manifest Manifest
}
