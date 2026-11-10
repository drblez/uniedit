//go:build windows

package platform

// directoryDescriptor передаёт уже открытый HANDLE в os.File; Go ReadDir
// использует GetFileInformationByHandleEx, сохраняя привязку к объекту каталога.
func directoryDescriptor(file *nativeFile) uintptr { return uintptr(file.handle) }
