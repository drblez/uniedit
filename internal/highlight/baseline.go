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

// Validate проверяет r: ненулевые operation/generation IDs, ключ встроенного лексера,
// SourceBytes≤MaxInt64, PageBytes 1..64 КиБ и CacheBytes между conservative
// minimum и 32 МиБ. Возвращает ErrInvalid либо nil; RAM admission и physical
// owner/ComputeGate caller обеспечивает отдельно.
func (r BaselineRequest) Validate() error {
	if r.OperationID == 0 || r.GenerationID == 0 || r.Key.Validate() != nil || r.SourceBytes > math.MaxInt64 || r.PageBytes == 0 || r.PageBytes > 64<<10 ||
		r.CacheBytes > 32<<20 || r.CacheBytes < 128*1024+4*(uint64(r.PageBytes)+512) || (r.Key.Language == Plain || r.Key.Language == Log) {
		return ErrInvalid
	}
	return nil
}

// BaselineResult возвращает исходные OperationID/GenerationID, Lines≥1,
// StyleBytes=SourceBytes, StateBytes/FoldBytes=(Lines+1)*4 и PeakCacheBytes
// не выше допуска. Окончательный Ready публикуется лишь после Sync/manifest verify.
type BaselineResult struct {
	OperationID, GenerationID, Lines, StyleBytes, StateBytes, FoldBytes, PeakCacheBytes uint64
}

// BaselineJob связывает Request с Streams handles в порядке source/styles/
// lines/states/folds одного physical worker и полным SourceSHA256 snapshot.
type BaselineJob struct {
	Request      BaselineRequest
	Streams      [5]uint64
	SourceSHA256 [32]byte
}

// BaselineReply объединяет Result численных счётчиков и Manifest устойчивых
// derived artifacts; caller проверяет оба с frozen Key перед Publish.
type BaselineReply struct {
	Result   BaselineResult
	Manifest Manifest
}
