// Package platform содержит файловые адаптеры для изолированного worker.
package platform

import (
	"context"
	"errors"
	"math"
)

var (
	// ErrInvalid — недопустимый запрос платформенного хранилища.
	ErrInvalid = errors.New("недопустимый запрос платформенного хранилища")
	// ErrPermissions — служебное хранилище не защищено.
	ErrPermissions = errors.New("служебное хранилище не защищено")
	// ErrClosed — ресурс хранилища закрыт.
	ErrClosed = errors.New("ресурс хранилища закрыт")
	// ErrDiskSpace — недостаточно подтверждённого свободного места.
	ErrDiskSpace = errors.New("недостаточно подтверждённого свободного места")
	// ErrStaleSpace — измерение свободного места устарело.
	ErrStaleSpace = errors.New("измерение свободного места устарело")
)

// CallKind — безопасное имя одного синхронного системного вызова для I/O permit, без пути/текста.
type CallKind string

// Виды I/O: OpenCall открывает, StatCall читает metadata, MkdirCall создаёт
// каталог, PermissionsCall проверяет права, ReadCall/WriteCall передают байты,
// SyncCall подтверждает запись, CloseCall закрывает, SpaceCall измеряет диск,
// SystemInfoCall читает сведения ОС. EnumerateCall/ShrinkCall описаны отдельно.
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
	// EnumerateCall ограничивает одну порцию чтения открытого directory handle.
	EnumerateCall CallKind = "Enumerate"
	// ShrinkCall ограничивает одно усечение собственного производного хвоста.
	ShrinkCall CallKind = "Shrink"
)

// Публикация имён: UnlinkCall удаляет имя, RenameCall перемещает,
// LinkCall создаёт жёсткую ссылку, ReplaceFileCall заменяет файл Windows.
const (
	UnlinkCall      CallKind = "Unlink"
	RenameCall      CallKind = "Rename"
	LinkCall        CallKind = "Link"
	ReplaceFileCall CallKind = "ReplaceFile"
)

// IOCall описывает Kind, непрозрачный Handle и Bytes одной порции.
// Publishing указывает изменение видимых имён, ConfirmsDurability — barrier
// подтверждения; флаги влияют на трактовку потерянного ответа, не заменяют I/O.
type IOCall struct {
	Publishing         bool
	ConfirmsDurability bool
	Kind               CallKind
	Handle             uint64
	Bytes              uint32
}

// PublicationEvidence сообщает PublicationConfirmed() — подтверждён ли
// физический исход публикации. false не доказывает отсутствие изменения имён.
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

// ObjectKind — закрытый вид private объекта; пользовательские пути в него не входят.
type ObjectKind string

// OpenMode задаёт право доступа к private объекту и возможность создать новое имя.
type OpenMode uint8

// Режимы: ReadOnly читает, ReadWrite открывает для записи, CreateNew
// создаёт исключительным образом. OpenOrCreate не усекает registry.
const (
	ReadOnly OpenMode = iota
	ReadWrite
	CreateNew
	// OpenOrCreate открывает private registry без усечения; запись разрешена после LockSession.
	OpenOrCreate
)

// validTransfer проверяет порцию до 256 КиБ и signed byte offset без переполнения.
func validTransfer(data []byte, offset int64) bool {
	return offset >= 0 && len(data) <= 256<<10 && uint64(len(data)) <= uint64(math.MaxInt64-offset)
}

// Private объекты: BaseObject/AddObject — raw stores, RootObject — metadata
// root, HistoryObject — история, RecoveryObject — recovery metadata, WALObject —
// журнал правок, SessionObject — сеанс, CacheObject — производные данные,
// ManifestObject — выбор поколения, SaveObject — журнал Save, TemporaryObject —
// временный файл; ExportObject удерживает checkpoint экспорта.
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
	// ExportObject хранит private pin/checkpoint/выбор экспорта, сохраняемый после закрытия панели.
	ExportObject ObjectKind = "export"
)

// valid проверяет закрытый набор видов private файлов.
func (kind ObjectKind) valid() bool {
	switch kind {
	case BaseObject, AddObject, RootObject, HistoryObject, RecoveryObject, WALObject, SessionObject, CacheObject, ManifestObject, TemporaryObject, SaveObject, ExportObject:
		return true
	default:
		return false
	}
}

// ObjectName связывает Kind, ненулевые ID и Generation. Имя формирует
// сам сервис; путь пользователя не может подменить capability private файла.
type ObjectName struct {
	Kind       ObjectKind
	ID         uint64
	Generation uint64
}

// Validate проверяет известный Kind и ненулевые ID/Generation name.
// Возвращает ErrInvalid либо nil, без файлового I/O.
func (name ObjectName) Validate() error {
	if !name.Kind.valid() || name.ID == 0 || name.Generation == 0 {
		return ErrInvalid
	}
	return nil
}

// storageError скрывает чувствительные детали I/O cause в отображаемом тексте.
type storageError struct{ cause error }

// Error возвращает фиксированный безопасный текст служебного I/O без пути.
func (err storageError) Error() string { return "ошибка служебного хранилища" }

// Unwrap возвращает сохранённую исходную причину для errors.Is/As.
// Полученную ошибку нельзя сериализовать в журнал без фильтрации чувствительных данных.
func (err storageError) Unwrap() error { return err.cause }

// safeError сохраняет nil либо оборачивает причину для безопасного показа/классификации.
func safeError(err error) error {
	if err == nil {
		return nil
	}
	return storageError{err}
}
