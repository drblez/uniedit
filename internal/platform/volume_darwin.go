//go:build darwin

package platform

import (
	"context"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/unix"
)

// sourceVolume подтверждает локальный APFS через fstatfs, отдельно отвергая виртуальные и сетевые тома.
func sourceVolume(ctx context.Context, gate IOGate, file *nativeFile, _ string, _ uint64) (source.VolumeType, error) {
	var stat unix.Statfs_t
	if err := gate.Do(ctx, IOCall{Kind: StatCall, Handle: file.token}, func() error { return unix.Fstatfs(file.fd, &stat) }); err != nil {
		return "", safeError(err)
	}
	var name []byte
	for _, b := range stat.Fstypename {
		if b == 0 {
			break
		}
		name = append(name, byte(b))
	}
	if string(name) == "apfs" && stat.Flags&unix.MNT_LOCAL != 0 {
		return source.APFS, nil
	}
	if string(name) == "devfs" || string(name) == "fdesc" {
		return source.VirtualVolume, nil
	}
	if stat.Flags&unix.MNT_LOCAL == 0 {
		return source.NetworkVolume, nil
	}
	return source.UnknownVolume, nil
}
