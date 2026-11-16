//go:build linux || darwin

package platform

import (
	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/unix"
	"os"
	"runtime"
)

func ordinarySavedVersion(file *os.File, generation uint64) (source.SourceVersion, error) {
	var stat unix.Stat_t
	err := unix.Fstat(int(file.Fd()), &stat)
	return source.SourceVersion{Generation: generation, Identity: saveIdentity(stat), Size: uint64(stat.Size),
		Modified: source.Timestamp{Seconds: stat.Mtim.Sec, Nanoseconds: uint32(stat.Mtim.Nsec)}}, err
}

func saveIdentity(s unix.Stat_t) source.FileIdentity {
	system := "Linux"
	if runtime.GOOS == "darwin" {
		system = "Darwin"
	}
	return source.FileIdentity{System: system, VolumeID: uint64(s.Dev), FileLow: s.Ino}
}
