//go:build linux

package platform

import (
	"context"
	"fmt"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/unix"
	"path/filepath"
	"strconv"
	"strings"
)

// mountPath строго декодирует octal escapes mountinfo, отвергая NUL и оборванные последовательности.
func mountPath(text string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] != '\\' {
			out.WriteByte(text[i])
			continue
		}
		if i+3 >= len(text) {
			return "", ErrInvalid
		}
		code, err := strconv.ParseUint(text[i+1:i+4], 8, 8)
		if err != nil || code == 0 {
			return "", ErrInvalid
		}
		out.WriteByte(byte(code))
		i += 3
	}
	return out.String(), nil
}

// linuxMountType выбирает самый глубокий mount для того же device; это различает общий magic ext2/3/4.
func linuxMountType(data []byte, path string, device uint64) (string, error) {
	best := ""
	filesystem := ""
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, " - ", 2)
		if len(parts) != 2 {
			continue
		}
		before, after := strings.Fields(parts[0]), strings.Fields(parts[1])
		if len(before) < 6 || len(after) < 3 {
			continue
		}
		dev := strings.SplitN(before[2], ":", 2)
		if len(dev) != 2 {
			continue
		}
		major, e1 := strconv.ParseUint(dev[0], 10, 32)
		minor, e2 := strconv.ParseUint(dev[1], 10, 32)
		if e1 != nil || e2 != nil || major != uint64(unix.Major(device)) || minor != uint64(unix.Minor(device)) {
			continue
		}
		mount, err := mountPath(before[4])
		if err != nil {
			return "", err
		}
		if path == mount || strings.HasPrefix(path, strings.TrimSuffix(mount, string(filepath.Separator))+string(filepath.Separator)) {
			if len(mount) > len(best) {
				best = mount
				filesystem = after[0]
			}
		}
	}
	return filesystem, nil
}

// sourceVolume классифицирует открытый том по fstatfs и при необходимости mountinfo, не по расширению пути.
func sourceVolume(ctx context.Context, gate IOGate, file *nativeFile, path string, device uint64) (source.VolumeType, error) {
	var stat unix.Statfs_t
	err := gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.token}, func() error { return unix.Fstatfs(file.fd, &stat) })
	if err != nil {
		return "", safeError(err)
	}
	switch uint64(stat.Type) {
	case unix.PROC_SUPER_MAGIC, unix.SYSFS_MAGIC, unix.DEBUGFS_MAGIC, unix.SECURITYFS_MAGIC, 0x63677270:
		return source.VirtualVolume, nil
	case unix.BTRFS_SUPER_MAGIC:
		return source.Btrfs, nil
	case unix.EXT4_SUPER_MAGIC:
		// ext2/3/4 имеют общий magic; write profile подтверждается mountinfo.
		data, err := readKernelMetadata(ctx, gate, fmt.Sprintf("/proc/%d/mountinfo", unix.Getpid()))
		if err != nil {
			return "", safeError(err)
		}
		kind, err := linuxMountType(data, path, device)
		if err != nil {
			return "", err
		}
		if kind == "ext4" {
			return source.Ext4, nil
		}
	}
	return source.UnknownVolume, nil
}
