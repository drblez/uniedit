//go:build linux || darwin

package platform

// directoryDescriptor передаёт уже открытый fd в os.File без Dup/нового lease.
func directoryDescriptor(file *nativeFile) uintptr { return uintptr(file.fd) }
