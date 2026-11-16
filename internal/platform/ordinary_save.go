package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"hash"
	"io"
	"os"

	"git.drblez.ru/drblez/uniedit/internal/source"
)

// ordinarySave записывает подготовленный текст обычными файловыми вызовами.
// Промежуточный файл позволяет завершить преобразование текста до записи назначения.
type ordinarySave struct {
	gate     IOGate
	path     string
	tempPath string
	temp     *ordinarySaveFile
	version  source.SourceVersion
	durable  bool
}

type ordinarySaveFile struct {
	gate   IOGate
	file   *os.File
	token  uint64
	digest hash.Hash
}

// OpenNativeSave создаёт операцию сохранения. Доступ к назначению проверяет ОС
// при открытии для записи; тип тома, владелец и списки доступа не запрашиваются.
func OpenNativeSave(ctx context.Context, gate IOGate, path string) (NativeSave, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &ordinarySave{gate: gate, path: path}, nil
}

func openOrdinarySaveFile(ctx context.Context, gate IOGate, call IOCall, open func() (*os.File, error)) (*ordinarySaveFile, error) {
	token, err := gate.AcquireFile(ctx)
	if err != nil {
		return nil, err
	}
	file := &ordinarySaveFile{gate: gate, token: token, digest: sha256.New()}
	call.Handle = token
	err = gate.Do(ctx, call, func() error {
		var openErr error
		file.file, openErr = open()
		return openErr
	})
	if file.file == nil {
		gate.ReleaseFile(token)
		return nil, safeError(err)
	}
	return file, safeError(err)
}

func (f *ordinarySaveFile) WriteAt(ctx context.Context, data []byte, offset int64) (int, error) {
	var n int
	err := f.gate.Do(ctx, IOCall{Kind: WriteCall, Handle: f.token, Bytes: uint32(len(data))}, func() error {
		var writeErr error
		n, writeErr = f.file.WriteAt(data, offset)
		return writeErr
	})
	_, _ = f.digest.Write(data[:n])
	return n, safeError(err)
}

func (f *ordinarySaveFile) Sync(ctx context.Context) error {
	return safeError(f.gate.Do(ctx, IOCall{Kind: SyncCall, Handle: f.token}, f.file.Sync))
}

func (f *ordinarySaveFile) Close(ctx context.Context) error {
	if f.file == nil {
		return nil
	}
	err := f.gate.Do(ctx, IOCall{Kind: CloseCall, Handle: f.token}, func() error {
		err := f.file.Close()
		f.file = nil
		f.gate.ReleaseFile(f.token)
		return err
	})
	return safeError(err)
}

func (b *ordinarySave) CreateTemp(ctx context.Context) (SaveTemp, error) {
	file, err := openOrdinarySaveFile(ctx, b.gate, IOCall{Kind: OpenCall}, func() (*os.File, error) {
		return os.CreateTemp("", "uniedit-save-")
	})
	b.temp = file
	if file == nil {
		return nil, err
	}
	b.tempPath = file.file.Name()
	return file, err
}

func (b *ordinarySave) CheckDestination(ctx context.Context, _ SaveOptions) error { return ctx.Err() }
func (b *ordinarySave) ArmPublication(ctx context.Context, _ SaveOptions) error   { return ctx.Err() }
func (b *ordinarySave) VerifyPublished(ctx context.Context) error                 { return ctx.Err() }
func (b *ordinarySave) SyncPublication(ctx context.Context) error                 { return ctx.Err() }
func (b *ordinarySave) RecordStage(ctx context.Context, stage SaveStage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if stage == SaveDurable {
		b.durable = true
	}
	return nil
}

// Publish следует обычным правилам ОС, включая переход по ссылкам и запись
// существующего файла без требования создавать файлы в его родительском каталоге.
func (b *ordinarySave) Publish(ctx context.Context, options SaveOptions) (publication SavePublication, failure error) {
	input, err := openOrdinarySaveFile(ctx, b.gate, IOCall{Kind: OpenCall}, func() (*os.File, error) { return os.Open(b.tempPath) })
	if input != nil {
		defer func() { failure = errors.Join(failure, input.Close(context.WithoutCancel(ctx))) }()
	}
	if err != nil {
		return SaveNotPublished, err
	}
	output, err := openOrdinarySaveFile(ctx, b.gate, IOCall{Kind: OpenCall, Publishing: true}, func() (*os.File, error) {
		return os.OpenFile(b.path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0666)
	})
	if output != nil {
		defer func() { failure = errors.Join(failure, output.Close(context.WithoutCancel(ctx))) }()
	}
	if err != nil {
		if output != nil {
			return SavePublicationUnknown, err
		}
		return SaveNotPublished, err
	}
	if err = b.copy(ctx, input, output); err != nil {
		return SavePublicationUnknown, err
	}
	if err = output.Sync(ctx); err != nil {
		return SavePublished, err
	}
	generation := uint64(1)
	if options.Existing {
		generation = options.Expected.Generation
	}
	err = b.gate.Do(ctx, IOCall{Kind: StatCall, Handle: output.token}, func() error {
		var statErr error
		b.version, statErr = ordinarySavedVersion(output.file, generation)
		return statErr
	})
	if err != nil {
		return SavePublished, safeError(err)
	}
	if err = output.Close(ctx); err != nil {
		return SavePublished, err
	}
	// Windows гарантирует окончательное время записи после закрытия:
	// https://learn.microsoft.com/windows/win32/sysinfo/file-times
	err = b.gate.Do(ctx, IOCall{Kind: StatCall}, func() error {
		info, statErr := os.Stat(b.path)
		if statErr != nil {
			return statErr
		}
		modified := info.ModTime()
		b.version.Modified = source.Timestamp{Seconds: modified.Unix(), Nanoseconds: uint32(modified.Nanosecond())}
		return nil
	})
	if err != nil {
		return SavePublished, safeError(err)
	}
	b.version.HasFullHash = true
	copy(b.version.FullHash[:], b.temp.digest.Sum(nil))
	return SavePublished, nil
}

func (b *ordinarySave) copy(ctx context.Context, input, output *ordinarySaveFile) error {
	buffer := make([]byte, 256<<10)
	for {
		var n int
		var eof bool
		err := b.gate.Do(ctx, IOCall{Kind: ReadCall, Handle: input.token, Bytes: uint32(len(buffer))}, func() error {
			var readErr error
			n, readErr = input.file.Read(buffer)
			eof = readErr == io.EOF
			if eof {
				return nil
			}
			return readErr
		})
		if err != nil {
			return safeError(err)
		}
		if n != 0 {
			writeErr := b.gate.Do(ctx, IOCall{Kind: WriteCall, Handle: output.token, Bytes: uint32(n), Publishing: true}, func() error {
				written, writeErr := output.file.Write(buffer[:n])
				if writeErr == nil && written != n {
					return io.ErrShortWrite
				}
				return writeErr
			})
			if writeErr != nil {
				return safeError(writeErr)
			}
		}
		if eof {
			return nil
		}
	}
}

func (b *ordinarySave) PublishedVersion() (source.SourceVersion, bool) { return b.version, b.durable }

func (b *ordinarySave) Close(ctx context.Context) error {
	if b.temp == nil {
		return nil
	}
	err := b.temp.Close(ctx)
	if err != nil {
		return err
	}
	return safeError(b.gate.Do(ctx, IOCall{Kind: UnlinkCall}, func() error { return os.Remove(b.tempPath) }))
}
