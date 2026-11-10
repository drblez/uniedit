//go:build linux

package platform

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Читаются только фиксированные kernel metadata/числовые PID. Эти виртуальные
// файлы не являются пользовательскими FileSource и не попадают в текст/логи.
func readKernelMetadata(ctx context.Context, gate IOGate, path string) ([]byte, error) {
	file, err := openNative(ctx, gate, unix.AT_FDCWD, path, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if file == nil {
		return nil, err
	}
	if err != nil {
		return nil, errors.Join(err, file.close(ctx, gate))
	}
	data := make([]byte, 256<<10)
	var n int
	err = gate.Do(ctx, IOCall{Kind: ReadCall, Handle: file.token, Bytes: uint32(len(data))}, func() error { var err error; n, err = unix.Pread(file.fd, data, 0); return err })
	if err == nil && n == len(data) {
		err = ErrMemoryUnknown
	}
	closeError := file.close(ctx, gate)
	if err != nil || closeError != nil {
		return nil, errors.Join(err, closeError)
	}
	if n < 0 || n > len(data) {
		return nil, ErrMemoryUnknown
	}
	return data[:n], nil
}

// meminfoValue читает точный ключ kB из proc meminfo и проверяет перевод в байты.
func meminfoValue(data []byte, key string) (uint64, error) {
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == key+":" && fields[2] == "kB" {
			value, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil {
				return 0, ErrMemoryUnknown
			}
			return checkedBytes(value, 1024)
		}
	}
	return 0, ErrMemoryUnknown
}

// cgroupRemaining берёт минимум свободного memory.max всех предков cgroup v2, без обхода за корень.
func cgroupRemaining(ctx context.Context, gate IOGate) (uint64, bool, error) {
	data, err := readKernelMetadata(ctx, gate, fmt.Sprintf("/proc/%d/cgroup", unix.Getpid()))
	if err != nil {
		return 0, false, err
	}
	path := ""
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "0::/") {
			path = strings.TrimPrefix(line, "0::")
			break
		}
	}
	if path == "" {
		return 0, false, ErrMemoryUnknown
	}
	for _, part := range strings.Split(path, "/") {
		if part == ".." {
			return 0, false, ErrMemoryUnknown
		}
	}
	base := "/sys/fs/cgroup"
	directory := filepath.Join(base, strings.TrimPrefix(path, "/"))
	remaining := ^uint64(0)
	bounded := false
	for {
		limitBytes, readError := readKernelMetadata(ctx, gate, filepath.Join(directory, "memory.max"))
		if readError != nil && !errors.Is(readError, unix.ENOENT) {
			return 0, false, readError
		}
		if readError == nil && strings.TrimSpace(string(limitBytes)) != "max" {
			limit, err := strconv.ParseUint(strings.TrimSpace(string(limitBytes)), 10, 64)
			if err != nil {
				return 0, false, ErrMemoryUnknown
			}
			usageBytes, err := readKernelMetadata(ctx, gate, filepath.Join(directory, "memory.current"))
			if err != nil {
				return 0, false, err
			}
			usage, err := strconv.ParseUint(strings.TrimSpace(string(usageBytes)), 10, 64)
			if err != nil {
				return 0, false, ErrMemoryUnknown
			}
			free := uint64(0)
			if usage < limit {
				free = limit - usage
			}
			remaining = min(remaining, free)
			bounded = true
		}
		if directory == base {
			break
		}
		parent := filepath.Dir(directory)
		if parent == directory || !strings.HasPrefix(parent, base) {
			return 0, false, ErrMemoryUnknown
		}
		directory = parent
	}
	return remaining, bounded, nil
}

// CollectMemory измеряет доступную память и суммарный RSS списка pids
// GUI/контролируемых workers под ctx через gate. Возвращает MemoryInfo
// с интервалом наблюдения либо ошибку аргументов/ОС/ErrMemoryUnknown;
// неподтверждённые данные нельзя использовать для допуска операции.
func CollectMemory(ctx context.Context, gate IOGate, pids []int) (MemoryInfo, error) {
	if ctx == nil || gate == nil || validatePIDs(pids) != nil {
		return MemoryInfo{}, ErrInvalid
	}
	started := time.Now()
	data, err := readKernelMetadata(ctx, gate, "/proc/meminfo")
	if err != nil {
		return MemoryInfo{}, safeError(err)
	}
	available, err := meminfoValue(data, "MemAvailable")
	if err != nil {
		return MemoryInfo{}, err
	}
	physical, err := meminfoValue(data, "MemTotal")
	if err != nil || available > physical {
		return MemoryInfo{}, ErrMemoryUnknown
	}
	remaining, bounded, err := cgroupRemaining(ctx, gate)
	if err != nil {
		return MemoryInfo{}, safeError(err)
	}
	if bounded {
		available = min(available, remaining)
	}
	var rss uint64
	for _, pid := range pids {
		data, err = readKernelMetadata(ctx, gate, fmt.Sprintf("/proc/%d/statm", pid))
		if err != nil {
			return MemoryInfo{}, safeError(err)
		}
		fields := strings.Fields(string(data))
		if len(fields) < 2 {
			return MemoryInfo{}, ErrMemoryUnknown
		}
		pages, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return MemoryInfo{}, ErrMemoryUnknown
		}
		value, err := checkedBytes(pages, uint64(unix.Getpagesize()))
		if err != nil {
			return MemoryInfo{}, err
		}
		if value > ^uint64(0)-rss {
			return MemoryInfo{}, ErrMemoryUnknown
		}
		rss += value
	}
	return MemoryInfo{AvailableBytes: available, PhysicalBytes: physical, RSSBytes: rss, ProcessCount: uint32(len(pids)), StartedAt: started, ObservedAt: time.Now(), Conservative: bounded}, nil
}
