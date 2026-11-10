package source

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
)

var (
	// ErrInvalidSource — недопустимые сведения об источнике.
	ErrInvalidSource = errors.New("недопустимые сведения об источнике")
	// ErrNotRegular — источник не является обычным файлом.
	ErrNotRegular = errors.New("источник не является обычным файлом")
	// ErrAccessDenied — чтение файла недоступно.
	ErrAccessDenied = errors.New("чтение файла недоступно")
	// ErrNaturalLimit — превышен диапазон файловых координат ОС.
	ErrNaturalLimit = errors.New("превышен диапазон файловых координат ОС")
)

// FileIdentity — физическая идентичность: System Linux/Windows/Darwin,
// VolumeID устройства/тома и FileHigh/FileLow file ID/inode. Ненулева хотя бы
// одна часть file ID; строка пути не является identity и может измениться.
type FileIdentity struct {
	System   string
	VolumeID uint64
	FileHigh uint64
	FileLow  uint64
}

// Validate проверяет identity.System Linux/Windows/Darwin и ненулевую пару
// FileHigh/FileLow. Возвращает ErrInvalidSource либо nil; не выполняет stat
// и не доказывает существование/доступность файла по метаданным.
func (identity FileIdentity) Validate() error {
	if (identity.System != "Linux" && identity.System != "Windows" && identity.System != "Darwin") ||
		(identity.FileHigh == 0 && identity.FileLow == 0) {
		return ErrInvalidSource
	}
	return nil
}

// Timestamp хранит Seconds Unix времени и Nanoseconds 0..999999999;
// наносекунды не округляются при сравнении наблюдаемой версии.
type Timestamp struct {
	Seconds     int64
	Nanoseconds uint32
}

// SourceVersion связывает ненулевую Generation, Identity, Size в байтах≤MaxInt64
// и Modified. HasFullHash означает проверенный FullHash SHA-256 всех raw bytes;
// при false hash нулевой. Наблюдаемые metadata не являются CAS с внешним писателем.
type SourceVersion struct {
	Generation  uint64
	Identity    FileIdentity
	Size        uint64
	Modified    Timestamp
	HasFullHash bool
	FullHash    [32]byte
}

// Validate проверяет ненулевую Generation, Identity, Nanoseconds<1e9 и
// нулевой FullHash при HasFullHash=false. Возвращает ErrInvalidSource,
// ErrNaturalLimit при Size>MaxInt64 либо nil; фактический hash/файл не читает.
func (version SourceVersion) Validate() error {
	if version.Generation == 0 || version.Identity.Validate() != nil || version.Modified.Nanoseconds >= 1_000_000_000 ||
		(!version.HasFullHash && version.FullHash != [32]byte{}) {
		return ErrInvalidSource
	}
	if version.Size > math.MaxInt64 {
		return ErrNaturalLimit
	}
	return nil
}

// ObservedEqual сравнивает наблюдаемые признаки, не обещая CAS с чужим писателем.
// Появление необязательного хеша не меняет версию при одинаковых метаданных.
// Для resume дополнительно проверяется хеш обработанного префикса.
func (version SourceVersion) ObservedEqual(other SourceVersion) bool {
	if version.Validate() != nil || other.Validate() != nil || version.Generation != other.Generation ||
		version.Identity != other.Identity || version.Size != other.Size || version.Modified != other.Modified {
		return false
	}
	return !version.HasFullHash || !other.HasFullHash || version.FullHash == other.FullHash
}

// VolumeType различает профиль локальной публикации NTFS/Ext4/Btrfs/APFS,
// UnknownVolume неизвестного тома, NetworkVolume сети и VirtualVolume pseudo-files.
type VolumeType string

// NTFS/Ext4/Btrfs/APFS — поддержанные локальные save profiles соответствующих ОС.
// UnknownVolume не доказывает безопасность публикации; NetworkVolume/VirtualVolume
// не получают молчаливый локальный atomic/durability контракт.
const (
	NTFS          VolumeType = "NTFS"
	Ext4          VolumeType = "ext4"
	Btrfs         VolumeType = "Btrfs"
	APFS          VolumeType = "APFS"
	UnknownVolume VolumeType = "Unknown"
	NetworkVolume VolumeType = "Network"
	VirtualVolume VolumeType = "Virtual"
)

// Valid возвращает true для NTFS/Ext4/Btrfs/APFS/UnknownVolume/NetworkVolume/
// VirtualVolume. Известность enum не означает пригодность безопасной публикации.
func (volume VolumeType) Valid() bool {
	return volume == NTFS || volume == Ext4 || volume == Btrfs || volume == APFS || volume == UnknownVolume || volume == NetworkVolume || volume == VirtualVolume
}

// Permissions хранит наблюдаемые Readable/Writable и RawMode нативных прав.
// Флаги не отменяют повторную проверку доступа/metadata перед Save.
type Permissions struct {
	Readable bool
	Writable bool
	RawMode  uint32
}

// Metadata возвращается inspector после реальной проверки: CanonicalPath и
// Identity физического файла, Size raw bytes, Modified timestamp, Regular тип.
// LinksFollowed/LinkCount описывают ссылки, Permissions — доступ, Volume — профиль
// тома. HasFullHash/FullHash подтверждают полный SHA-256 только при явном наличии.
// Пути предназначены для local UI/state, не для диагностического журнала.
type Metadata struct {
	CanonicalPath string
	Identity      FileIdentity
	Size          uint64
	Modified      Timestamp
	Regular       bool
	LinksFollowed bool
	LinkCount     uint64
	Permissions   Permissions
	Volume        VolumeType
	HasFullHash   bool
	FullHash      [32]byte
}

// Inspector реализуется ограниченным worker I/O; синхронный Stat в GUI запрещён.
type Inspector interface {
	// Inspect под ctx проверяет абсолютный path и возвращает metadata либо ошибку
	// I/O/доступа/отмены; caller не получает owned descriptor.
	Inspect(ctx context.Context, path string) (Metadata, error)
}

// OpenOptions задаёт абсолютный BasePath для относительного ввода, необязательный
// ScopeRoot области, явное AllowSymlinks и ненулевую Generation версии.
// Область проверяется до/после canonical path, ссылки не разрешаются молча.
type OpenOptions struct {
	BasePath      string
	ScopeRoot     string
	AllowSymlinks bool
	Generation    uint64
}

// FileSource — описание, не владелец descriptor: ID ненулевой, Path
// нормализован, CanonicalPath подтверждён inspector, Version фиксирует metadata.
// Permissions/Volume/LinksFollowed/LinkCount нужны для допуска чтения/Save.
// String/GoString скрывают пути при обычном fmt форматировании.
type FileSource struct {
	ID            uint64
	Path          string
	CanonicalPath string
	Version       SourceVersion
	Permissions   Permissions
	Volume        VolumeType
	LinksFollowed bool
	LinkCount     uint64
}

// String защищает обычное диагностическое форматирование от раскрытия пути.
func (file FileSource) String() string { return fmt.Sprintf("FileSource(ID=%d)", file.ID) }

// GoString возвращает безопасное FileSource(ID=...) для fmt %#v, скрывая
// Path/CanonicalPath и metadata. Параметров нет; исходник не открывает.
func (file FileSource) GoString() string { return file.String() }

// inspectError хранит скрытую cause отказа inspector с фиксированным Error().
type inspectError struct{ cause error }

// Error возвращает фиксированное безопасное сообщение проверки источника,
// не включая cause, путь и пользовательский текст.
func (err inspectError) Error() string {
	return "не удалось проверить локальный источник"
}

// Unwrap возвращает сохранённую исходную причину для errors.Is/As.
// Полученную ошибку нельзя сериализовать в журнал без фильтрации чувствительных данных.
func (err inspectError) Unwrap() error { return err.cause }

// OpenFileSource принимает ctx, заимствованный inspector, ненулевой id,
// input путь и options с BasePath/ScopeRoot/AllowSymlinks/ненулевой Generation.
// Нормализует путь, проверяет реальную metadata/права/тип/область и возвращает
// FileSource либо безопасную ошибку пути/доступа/ссылки/версии/отмены.
// Дескриптор не возвращает; source description не разрешает обходить дальнейшую
// проверку версии перед чтением/Save и не логируется как обычная структура.
func OpenFileSource(ctx context.Context, inspector Inspector, id uint64, input string, options OpenOptions) (FileSource, error) {
	if ctx == nil || inspector == nil || id == 0 || options.Generation == 0 {
		return FileSource{}, ErrInvalidSource
	}
	if err := ctx.Err(); err != nil {
		return FileSource{}, err
	}
	path, err := NormalizePath(options.BasePath, input)
	if err != nil {
		return FileSource{}, err
	}
	if options.ScopeRoot != "" && !WithinRoot(options.ScopeRoot, path) {
		return FileSource{}, ErrOutsideScope
	}
	metadata, err := inspector.Inspect(ctx, path)
	if err != nil {
		return FileSource{}, inspectError{err}
	}
	if err := ctx.Err(); err != nil {
		return FileSource{}, err
	}
	if !metadata.Regular || metadata.Volume == VirtualVolume {
		return FileSource{}, ErrNotRegular
	}
	if !metadata.Permissions.Readable {
		return FileSource{}, ErrAccessDenied
	}
	canonical, err := NormalizePath("", metadata.CanonicalPath)
	if err != nil || !filepath.IsAbs(canonical) || !metadata.Volume.Valid() {
		return FileSource{}, ErrInvalidSource
	}
	if metadata.LinksFollowed && !options.AllowSymlinks {
		return FileSource{}, ErrSymlink
	}
	if options.ScopeRoot != "" && !WithinRoot(options.ScopeRoot, canonical) {
		return FileSource{}, ErrOutsideScope
	}
	version := SourceVersion{Generation: options.Generation, Identity: metadata.Identity, Size: metadata.Size,
		Modified: metadata.Modified, HasFullHash: metadata.HasFullHash, FullHash: metadata.FullHash}
	if err := version.Validate(); err != nil {
		return FileSource{}, err
	}
	return FileSource{ID: id, Path: path, CanonicalPath: canonical, Version: version,
		Permissions: metadata.Permissions, Volume: metadata.Volume, LinksFollowed: metadata.LinksFollowed, LinkCount: metadata.LinkCount}, nil
}

// SupportsSafeSave возвращает предварительную пригодность file к Save: checked
// version, чтение/запись, одна ссылка, отсутствие перехода symlink и локальный
// NTFS/Ext4/Btrfs/APFS соответствующей ОС. I/O не выполняет; фактические права,
// metadata и publication outcome повторно проверяет Save backend.
func (file FileSource) SupportsSafeSave() bool {
	profile := file.Version.Identity.System == "Windows" && file.Volume == NTFS || file.Version.Identity.System == "Linux" && (file.Volume == Ext4 || file.Volume == Btrfs) || file.Version.Identity.System == "Darwin" && file.Volume == APFS
	return file.Version.Validate() == nil && file.Permissions.Readable && file.Permissions.Writable && !file.LinksFollowed && file.LinkCount == 1 && profile
}
