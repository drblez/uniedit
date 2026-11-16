//go:build windows

package platform

import (
	"git.drblez.ru/drblez/uniedit/internal/source"
	"golang.org/x/sys/windows"
	"os"
)

func ordinarySavedVersion(file *os.File, generation uint64) (source.SourceVersion, error) {
	var info windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info)
	return windowsSaveVersion(info, generation), err
}

func windowsSaveIdentity(info windows.ByHandleFileInformation) source.FileIdentity {
	return source.FileIdentity{System: "Windows", VolumeID: uint64(info.VolumeSerialNumber), FileLow: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)}
}

// windowsSaveSize объединяет high/low DWORD размера файла.
func windowsSaveSize(info windows.ByHandleFileInformation) uint64 {
	return uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow)
}

// windowsSaveVersion переводит FILETIME в Unix seconds/nanos для той же identity/generation без полного hash.
func windowsSaveVersion(info windows.ByHandleFileInformation, generation uint64) source.SourceVersion {
	ticks := uint64(info.LastWriteTime.HighDateTime)<<32 | uint64(info.LastWriteTime.LowDateTime)
	return source.SourceVersion{Generation: generation, Identity: windowsSaveIdentity(info), Size: windowsSaveSize(info), Modified: source.Timestamp{Seconds: int64(ticks/10000000) - 11644473600, Nanoseconds: uint32(ticks%10000000) * 100}}
}
