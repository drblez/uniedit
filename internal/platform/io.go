// Package platform содержит файловые адаптеры для изолированного worker.
package platform

import (
	"context"
	"errors"
	"math"
)

var (
	ErrInvalid     = errors.New("недопустимый запрос платформенного хранилища")
	ErrPermissions = errors.New("служебное хранилище не защищено")
	ErrClosed      = errors.New("ресурс хранилища закрыт")
	ErrDiskSpace   = errors.New("недостаточно подтверждённого свободного места")
	ErrStaleSpace  = errors.New("измерение свободного места устарело")
)

type CallKind string

const (
	OpenCall        CallKind = "Open"
	StatCall        CallKind = "Stat"
	MkdirCall       CallKind = "Mkdir"
	PermissionsCall CallKind = "Permissions"
	ReadCall        CallKind = "ReadAt"
	WriteCall       CallKind = "WriteAt"
	SyncCall        CallKind = "Sync"
	CloseCall       CallKind = "Close"
	SpaceCall       CallKind = "Space"
	SystemInfoCall  CallKind = "SystemInfo"
)

const (
	UnlinkCall      CallKind = "Unlink"
	RenameCall      CallKind = "Rename"
	LinkCall        CallKind = "Link"
	ReplaceFileCall CallKind = "ReplaceFile"
)

type IOCall struct {
	Publishing         bool
	ConfirmsDurability bool
	Kind               CallKind
	Handle             uint64
	Bytes              uint32
}

type PublicationEvidence interface{ PublicationConfirmed() bool }

// IOGate выдаётся файловому владельцу worker. Do запрашивает BeginIO/permit до
// синхронного action и сообщает EndIO после него; сам не запускает action в фоне.
// AcquireFile резервирует один из 16 дескрипторов до Open. После неудачного Close
// слот остаётся за владельцем до подтверждённого выхода процесса.
type IOGate interface {
	AcquireFile(context.Context) (uint64, error)
	ReleaseFile(uint64)
	Do(context.Context, IOCall, func() error) error
}

type ObjectKind string

type OpenMode uint8

const (
	ReadOnly OpenMode = iota
	ReadWrite
	CreateNew
	// OpenOrCreate открывает private registry без усечения; запись разрешена после LockSession.
	OpenOrCreate
)

func validTransfer(data []byte, offset int64) bool {
	return offset >= 0 && len(data) <= 256<<10 && uint64(len(data)) <= uint64(math.MaxInt64-offset)
}

const (
	BaseObject      ObjectKind = "base"
	AddObject       ObjectKind = "add"
	RootObject      ObjectKind = "root"
	HistoryObject   ObjectKind = "history"
	RecoveryObject  ObjectKind = "recovery"
	WALObject       ObjectKind = "wal"
	SessionObject   ObjectKind = "session"
	CacheObject     ObjectKind = "cache"
	ManifestObject  ObjectKind = "manifest"
	SaveObject      ObjectKind = "save"
	TemporaryObject ObjectKind = "temp"
)

func (kind ObjectKind) valid() bool {
	switch kind {
	case BaseObject, AddObject, RootObject, HistoryObject, RecoveryObject, WALObject, SessionObject, CacheObject, ManifestObject, TemporaryObject, SaveObject:
		return true
	default:
		return false
	}
}

type ObjectName struct {
	Kind       ObjectKind
	ID         uint64
	Generation uint64
}

func (name ObjectName) Validate() error {
	if !name.Kind.valid() || name.ID == 0 || name.Generation == 0 {
		return ErrInvalid
	}
	return nil
}

type storageError struct{ cause error }

func (err storageError) Error() string { return "ошибка служебного хранилища" }
func (err storageError) Unwrap() error { return err.cause }

func safeError(err error) error {
	if err == nil {
		return nil
	}
	return storageError{err}
}
