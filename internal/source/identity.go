package source

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
)

var (
	ErrInvalidSource = errors.New("недопустимые сведения об источнике")
	ErrNotRegular    = errors.New("источник не является обычным файлом")
	ErrAccessDenied  = errors.New("чтение файла недоступно")
	ErrNaturalLimit  = errors.New("превышен диапазон файловых координат ОС")
)

type FileIdentity struct {
	System   string
	VolumeID uint64
	FileHigh uint64
	FileLow  uint64
}

func (identity FileIdentity) Validate() error {
	if (identity.System != "Linux" && identity.System != "Windows" && identity.System != "Darwin") ||
		(identity.FileHigh == 0 && identity.FileLow == 0) {
		return ErrInvalidSource
	}
	return nil
}

type Timestamp struct {
	Seconds     int64
	Nanoseconds uint32
}

type SourceVersion struct {
	Generation  uint64
	Identity    FileIdentity
	Size        uint64
	Modified    Timestamp
	HasFullHash bool
	FullHash    [32]byte
}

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

type VolumeType string

const (
	NTFS          VolumeType = "NTFS"
	Ext4          VolumeType = "ext4"
	Btrfs         VolumeType = "Btrfs"
	APFS          VolumeType = "APFS"
	UnknownVolume VolumeType = "Unknown"
	NetworkVolume VolumeType = "Network"
	VirtualVolume VolumeType = "Virtual"
)

func (volume VolumeType) Valid() bool {
	return volume == NTFS || volume == Ext4 || volume == Btrfs || volume == APFS || volume == UnknownVolume || volume == NetworkVolume || volume == VirtualVolume
}

type Permissions struct {
	Readable bool
	Writable bool
	RawMode  uint32
}

// Metadata возвращается инспектором после реальной проверки объекта/прав доступа.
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
	Inspect(context.Context, string) (Metadata, error)
}

type OpenOptions struct {
	BasePath      string
	ScopeRoot     string
	AllowSymlinks bool
	Generation    uint64
}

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
func (file FileSource) String() string   { return fmt.Sprintf("FileSource(ID=%d)", file.ID) }
func (file FileSource) GoString() string { return file.String() }

type inspectError struct{ cause error }

func (err inspectError) Error() string {
	return "не удалось проверить локальный источник"
}
func (err inspectError) Unwrap() error { return err.cause }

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

func (file FileSource) SupportsSafeSave() bool {
	profile := file.Version.Identity.System == "Windows" && file.Volume == NTFS || file.Version.Identity.System == "Linux" && (file.Volume == Ext4 || file.Volume == Btrfs) || file.Version.Identity.System == "Darwin" && file.Volume == APFS
	return file.Version.Validate() == nil && file.Permissions.Readable && file.Permissions.Writable && !file.LinksFollowed && file.LinkCount == 1 && profile
}
