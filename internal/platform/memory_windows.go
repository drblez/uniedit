//go:build windows

package platform

import (
	"context"
	"errors"
	"golang.org/x/sys/windows"
	"time"
	"unsafe"
)

var memoryKernel = windows.NewLazySystemDLL("kernel32.dll")
var globalMemoryStatus = memoryKernel.NewProc("GlobalMemoryStatusEx")
var processMemoryInfo = memoryKernel.NewProc("K32GetProcessMemoryInfo")
var isProcessInJob = memoryKernel.NewProc("IsProcessInJob")

type memoryStatus struct {
	Length, Load                                                                                         uint32
	TotalPhys, AvailPhys, TotalPageFile, AvailPageFile, TotalVirtual, AvailVirtual, AvailExtendedVirtual uint64
}
type memoryCounters struct {
	Size, PageFaults                                                                                           uint32
	PeakWorkingSet, WorkingSet, PeakPaged, Paged, PeakNonPaged, NonPaged, PageFile, PeakPageFile, PrivateUsage uintptr
}

func windowsCallOK(result uintptr, err error) error {
	if result != 0 {
		return nil
	}
	if err != nil && err != windows.ERROR_SUCCESS {
		return err
	}
	return ErrMemoryUnknown
}

func CollectMemory(ctx context.Context, gate IOGate, pids []int) (MemoryInfo, error) {
	if ctx == nil || gate == nil || validatePIDs(pids) != nil {
		return MemoryInfo{}, ErrInvalid
	}
	started := time.Now()
	status := memoryStatus{Length: uint32(unsafe.Sizeof(memoryStatus{}))}
	err := gate.Do(ctx, IOCall{Kind: SystemInfoCall}, func() error {
		result, _, err := globalMemoryStatus.Call(uintptr(unsafe.Pointer(&status)))
		return windowsCallOK(result, err)
	})
	if err != nil {
		return MemoryInfo{}, safeError(err)
	}
	available := min(status.AvailPhys, status.AvailPageFile)
	var rss uint64
	for _, pid := range pids {
		token, err := gate.AcquireFile(ctx)
		if err != nil {
			return MemoryInfo{}, err
		}
		var handle windows.Handle
		err = gate.Do(ctx, IOCall{Kind: OpenCall, Handle: token}, func() error {
			var err error
			handle, err = windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(pid))
			return err
		})
		if handle == 0 {
			gate.ReleaseFile(token)
			return MemoryInfo{}, safeError(err)
		}
		if err != nil {
			return MemoryInfo{}, safeError(err)
		}
		counters := memoryCounters{Size: uint32(unsafe.Sizeof(memoryCounters{}))}
		readError := gate.Do(ctx, IOCall{Kind: SystemInfoCall, Handle: token}, func() error {
			result, _, err := processMemoryInfo.Call(uintptr(handle), uintptr(unsafe.Pointer(&counters)), uintptr(counters.Size))
			return windowsCallOK(result, err)
		})
		closeError := gate.Do(ctx, IOCall{Kind: CloseCall, Handle: token}, func() error { return windows.CloseHandle(handle) })
		if closeError == nil {
			gate.ReleaseFile(token)
		}
		if readError != nil || closeError != nil {
			return MemoryInfo{}, safeError(errors.Join(readError, closeError))
		}
		if uint64(counters.WorkingSet) > ^uint64(0)-rss {
			return MemoryInfo{}, ErrMemoryUnknown
		}
		rss += uint64(counters.WorkingSet)
	}
	var inJob int32
	err = gate.Do(ctx, IOCall{Kind: SystemInfoCall}, func() error {
		result, _, err := isProcessInJob.Call(uintptr(windows.CurrentProcess()), 0, uintptr(unsafe.Pointer(&inJob)))
		return windowsCallOK(result, err)
	})
	if err != nil {
		return MemoryInfo{}, safeError(err)
	}
	if inJob != 0 {
		var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		err = gate.Do(ctx, IOCall{Kind: SystemInfoCall}, func() error {
			return windows.QueryInformationJobObject(0, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)), nil)
		})
		if err != nil {
			return MemoryInfo{}, safeError(err)
		}
		for _, bound := range []struct {
			flag        uint32
			limit, peak uintptr
		}{{windows.JOB_OBJECT_LIMIT_JOB_MEMORY, limits.JobMemoryLimit, limits.PeakJobMemoryUsed}, {windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY, limits.ProcessMemoryLimit, limits.PeakProcessMemoryUsed}} {
			if limits.BasicLimitInformation.LimitFlags&bound.flag != 0 {
				free := uint64(0)
				if bound.peak < bound.limit {
					free = uint64(bound.limit - bound.peak)
				}
				available = min(available, free)
			}
		}
	}
	if available > status.TotalPhys {
		return MemoryInfo{}, ErrMemoryUnknown
	}
	return MemoryInfo{AvailableBytes: available, RSSBytes: rss, PhysicalBytes: status.TotalPhys, ProcessCount: uint32(len(pids)), StartedAt: started, ObservedAt: time.Now(), Conservative: inJob != 0}, nil
}
