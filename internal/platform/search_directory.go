package platform

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// DirectoryEntry содержит одно исходное имя без неявного UTF-8 преобразования.
type DirectoryEntry struct {
	// Name — raw bytes имени; JSON кодирует их base64, поэтому invalid UTF-8 не
	// превращается молча в другое имя. Клиент явно перечисляет такой пропуск.
	Name []byte
	// Kind — File/Directory/Link/Other; ссылки не обходятся.
	Kind string
}

// SearchDirectory — readonly capability одного каталога, открытого без ссылок.
// os.File получает владение тем же native descriptor, не создавая второй lease.
// Close согласует его состояние с nativeFile, поэтому double-close невозможен.
type SearchDirectory struct {
	// mu сериализует чтение курсора и закрытие; dir/file владеют одним descriptor.
	mu   sync.Mutex
	dir  *StateDir
	file *os.File
	// path используется только для имени os.File, не для рекурсивного обхода.
	path string
	// attempted/closeError сохраняют единственный исход OS Close без слепого повтора.
	attempted  bool
	closeError error
}

// OpenSearchDirectory открывает существующий absolute каталог через gate без
// следования ссылкам и без требований private mode к пользовательскому каталогу.
// ctx ограничивает I/O; возвращает capability либо ошибку. Ненулевой результат
// даже с ошибкой caller закрывает/удерживает до подтверждённого Close/Wait.
func OpenSearchDirectory(ctx context.Context, gate IOGate, absolute string) (*SearchDirectory, error) {
	if ctx == nil || gate == nil || !filepath.IsAbs(absolute) {
		return nil, ErrInvalid
	}
	dir, err := openStateRoot(ctx, gate, absolute, false, false)
	if dir == nil {
		return nil, err
	}
	return &SearchDirectory{dir: dir, path: absolute}, err
}

// ReadPage перечисляет до 64 элементов через текущий directory handle. ctx
// управляет I/O deadline/отменой. Возвращает собственные names, eof и ошибку;
// пустой пакет без eof не считается завершением. Вся инициализация os.File и
// underlying ReadDir находится внутри контролируемого Enumerate шага.
func (d *SearchDirectory) ReadPage(ctx context.Context) ([]DirectoryEntry, bool, error) {
	if d == nil || ctx == nil {
		return nil, false, ErrInvalid
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.attempted || d.dir == nil || !d.dir.ready {
		return nil, false, ErrClosed
	}
	var entries []os.DirEntry
	var eof bool
	err := d.dir.gate.Do(ctx, IOCall{Kind: EnumerateCall, Handle: d.dir.current.token, Bytes: 64 << 10}, func() error {
		if d.file == nil {
			d.file = os.NewFile(directoryDescriptor(d.dir.current), d.path)
			if d.file == nil {
				return ErrInvalid
			}
		}
		var err error
		entries, err = d.file.ReadDir(64)
		if errors.Is(err, io.EOF) {
			eof = true
			return nil
		}
		return err
	})
	if err != nil {
		return nil, false, safeError(err)
	}
	out := make([]DirectoryEntry, 0, len(entries))
	for _, entry := range entries {
		kind := "File"
		if entry.Type()&os.ModeSymlink != 0 {
			kind = "Link"
		} else if entry.IsDir() {
			kind = "Directory"
		} else if entry.Type()&os.ModeType != 0 {
			kind = "Other"
		}
		out = append(out, DirectoryEntry{Name: []byte(entry.Name()), Kind: kind})
	}
	return out, eof, nil
}

// Close подтверждает закрытие единственного descriptor в пределах ctx. Повтор
// после OS Close возвращает тот же исход, не закрывает повторно переиспользованный
// fd. При отказе gate до входа в Close capability остаётся у caller до cleanup/Wait.
func (d *SearchDirectory) Close(ctx context.Context) error {
	if d == nil || ctx == nil {
		return ErrInvalid
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.attempted {
		return d.closeError
	}
	if d.file != nil {
		err := d.dir.gate.Do(ctx, IOCall{Kind: CloseCall, Handle: d.dir.current.token}, func() error {
			d.attempted = true
			return d.file.Close()
		})
		if d.attempted {
			d.dir.current.closeAttempted = true
			d.dir.current.closeError = err
			d.closeError = safeError(err)
			if err == nil {
				d.dir.gate.ReleaseFile(d.dir.current.token)
				d.file = nil
			}
		}
		if err != nil {
			return safeError(err)
		}
	}
	if err := d.dir.Close(ctx); err != nil {
		d.closeError = err
		return err
	}
	d.attempted = true
	return nil
}
