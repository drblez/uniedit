package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

type SaveOutcome string

const (
	SaveSucceeded              SaveOutcome = "Saved"
	SaveCancelledBeforePublish SaveOutcome = "CancelledBeforePublish"
	SaveConflict               SaveOutcome = "Conflict"
	SaveFailedBeforePublish    SaveOutcome = "FailedBeforePublish"
	SaveDurabilityUncertain    SaveOutcome = "PublishedDurabilityUncertain"
	SaveNeedsRecovery          SaveOutcome = "RecoveryRequired"
)

type SaveStage = platform.SaveStage

const (
	SavePrepared       = platform.SavePrepared
	SaveVersionChecked = platform.SaveVersionChecked
	SavePublishedStage = platform.SavePublishedStage
	SaveDurable        = platform.SaveDurable
)

type SavePublication = platform.SavePublication

const (
	// Zero value не утверждает, что неудавшаяся замена оставила имена прежними.
	SavePublicationUnknown = platform.SavePublicationUnknown
	SaveNotPublished       = platform.SaveNotPublished
	SavePublished          = platform.SavePublished
)

var ErrSaveConflict = platform.ErrSaveConflict

type SaveOptions = platform.SaveOptions
type SaveImage struct {
	Snapshot document.DocumentSnapshot
	// Stream читает закреплённый целый root. Каждая заимствованная порция ≤256 КиБ.
	Stream func(context.Context, func([]byte) error) error
}
type SaveResult struct {
	ModelUpdated bool
	Outcome      SaveOutcome
	Stage        SaveStage
	Snapshot     document.DocumentSnapshot
}
type saveError struct {
	operationID uint64
	outcome     SaveOutcome
	cause       error
}

func (e *saveError) Error() string {
	return fmt.Sprintf("сохранение: %s (ID %d)", e.outcome, e.operationID)
}
func (e *saveError) Unwrap() error { return e.cause }

type SaveTemp = platform.SaveTemp

// SaveBackend — capability одной операции State owner. Каждый файловый syscall
// получает отдельный permit. CheckDestination держит кооперативную блокировку,
// сверяет identity/metadata и полный hash; это не CAS с внешним писателем.
// ArmPublication проверяет права/том/ссылки, готовит backup и durable manifest.
// При неизвестном исходе/Cancel физические участники удерживаются до Wait и
// обследования. В этом интерфейсе нет автоматического удаления или слепого retry.
type SaveBackend interface {
	CreateTemp(context.Context) (SaveTemp, error)
	RecordStage(context.Context, SaveStage) error
	CheckDestination(context.Context, SaveOptions) error
	ArmPublication(context.Context, SaveOptions) error
	Publish(context.Context, SaveOptions) (SavePublication, error)
	VerifyPublished(context.Context) error
	SyncPublication(context.Context) error
}

// RunSave выполняется вне Qt-потока. Вызвавший код удерживает snapshot/worker
// capability и отмечает именно result.Snapshot сохранённым только при Saved.
func RunSave(ctx context.Context, operationID uint64, image SaveImage, options SaveOptions, backend SaveBackend) (result SaveResult, failure error) {
	result.Snapshot = image.Snapshot
	publicationAttempted, published := false, false
	beforeFailure := func(err error) error {
		result.Outcome = SaveFailedBeforePublish
		if errors.Is(err, ErrSaveConflict) {
			result.Outcome = SaveConflict
		} else if errors.Is(err, context.Canceled) {
			result.Outcome = SaveCancelledBeforePublish
		}
		return err
	}
	err := Guard(operationID, Save, func() error {
		if ctx == nil || operationID == 0 || backend == nil || image.Stream == nil || image.Snapshot.ID == 0 || image.Snapshot.RootID == 0 || image.Snapshot.Revision == 0 || image.Snapshot.Format.Validate() != nil || !image.Snapshot.Mode.Valid() {
			return beforeFailure(ErrInvalid)
		}
		if options.Existing {
			if options.Expected.Validate() != nil || !options.Expected.HasFullHash {
				return beforeFailure(ErrInvalid)
			}
		} else if options.Expected != (source.SourceVersion{}) {
			return beforeFailure(ErrInvalid)
		}
		if err := ctx.Err(); err != nil {
			return beforeFailure(err)
		}
		temp, err := backend.CreateTemp(ctx)
		if err != nil {
			return beforeFailure(err)
		}
		if temp == nil {
			return beforeFailure(ErrInvalid)
		}
		offset := uint64(0)
		writeChunk := func(data []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if len(data) > 256<<10 || uint64(len(data)) > math.MaxInt64-offset {
				return ErrInvalid
			}
			if len(data) == 0 {
				return nil
			}
			n, err := temp.WriteAt(ctx, data, int64(offset))
			if err != nil {
				return err
			}
			if n != len(data) {
				return io.ErrShortWrite
			}
			offset += uint64(n)
			return nil
		}
		var streamError error
		err = image.Stream(ctx, func(data []byte) error {
			if streamError == nil {
				streamError = writeChunk(data)
			}
			return streamError
		})
		err = errors.Join(err, streamError)
		if err != nil {
			return beforeFailure(err)
		}
		if err = temp.Sync(ctx); err != nil {
			return beforeFailure(err)
		}
		if err = temp.Close(ctx); err != nil {
			return beforeFailure(err)
		}
		if err = backend.RecordStage(ctx, SavePrepared); err != nil {
			return beforeFailure(err)
		}
		result.Stage = SavePrepared
		if err = backend.CheckDestination(ctx, options); err != nil {
			return beforeFailure(err)
		}
		if err = backend.RecordStage(ctx, SaveVersionChecked); err != nil {
			return beforeFailure(err)
		}
		result.Stage = SaveVersionChecked
		if err = backend.ArmPublication(ctx, options); err != nil {
			return beforeFailure(err)
		}
		if err = ctx.Err(); err != nil {
			return beforeFailure(err)
		}
		publicationAttempted = true
		publication, err := backend.Publish(ctx, options)
		if publication == SaveNotPublished {
			publicationAttempted = false
			if err == nil {
				err = ErrInvalid
			}
			return beforeFailure(err)
		}
		if publication != SavePublished {
			result.Outcome = SaveNeedsRecovery
			if err == nil {
				err = ErrInvalid
			}
			return err
		}
		published = true
		result.Stage = SavePublishedStage
		result.Outcome = SaveDurabilityUncertain
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = backend.RecordStage(ctx, SavePublishedStage); err != nil {
			return err
		}
		if err = backend.VerifyPublished(ctx); err != nil {
			result.Outcome = SaveNeedsRecovery
			return err
		}
		if err = backend.SyncPublication(ctx); err != nil {
			return err
		}
		if err = backend.RecordStage(ctx, SaveDurable); err != nil {
			return err
		}
		result.Stage, result.Outcome = SaveDurable, SaveSucceeded
		return nil
	})
	if err != nil {
		if result.Outcome == "" {
			if published {
				result.Outcome = SaveDurabilityUncertain
			} else if publicationAttempted {
				result.Outcome = SaveNeedsRecovery
			} else {
				_ = beforeFailure(err)
			}
		}
		return result, &saveError{operationID: operationID, outcome: result.Outcome, cause: err}
	}
	return result, nil
}

// SaveFrozenRoot удерживает pin на весь Save, включая Verify/Sync/manifest.
// Close снимка остаётся у владельца операции: uncertain исход требует сохранить
// его до Wait/обследования. Поздний Save не меняет новую SourceID привязку.
func SaveFrozenRoot(ctx context.Context, operationID uint64, doc *document.Document, snapshot *document.RootSnapshot, resolver source.PieceResolver, options SaveOptions, backend SaveBackend, newSourceID uint64) (result SaveResult, failure error) {
	if ctx == nil || doc == nil || snapshot == nil || resolver == nil || !options.Existing && newSourceID == 0 {
		return result, ErrInvalid
	}
	if doc.IsReadOnly() {
		return result, document.ErrReadOnly
	}
	codec, err := source.NewRootSerializer(resolver)
	if err != nil {
		return result, err
	}
	failure = snapshot.Use(ctx, func(root *document.Root, saved document.DocumentSnapshot) error {
		if newSourceID != 0 && newSourceID == saved.SourceID {
			return ErrInvalid
		}
		current := doc.Snapshot()
		if current.ID != saved.ID || current.SourceID != saved.SourceID || saved.SourceID == 0 && newSourceID == 0 {
			return document.ErrStale
		}
		var err error
		result, err = RunSave(ctx, operationID, SaveImage{Snapshot: saved, Stream: func(ctx context.Context, emit func([]byte) error) error { return root.Serialize(ctx, codec, emit) }}, options, backend)
		if err != nil || result.Outcome != SaveSucceeded {
			return err
		}
		if newSourceID != 0 {
			err = doc.BindSavedSource(saved.SourceID, newSourceID, saved)
		} else {
			err = doc.MarkSaved(saved)
		}
		result.ModelUpdated = err == nil
		return err
	})
	return result, failure
}
