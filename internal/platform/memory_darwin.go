//go:build darwin && cgo

package platform

/*
#cgo darwin LDFLAGS: -lproc
#include <stdint.h>
#include <mach/mach.h>
#include <libproc.h>
#include <sys/sysctl.h>

static int uniedit_host_memory(uint64_t *available, uint64_t *physical) {
    vm_statistics64_data_t stats;
    mach_msg_type_number_t count = HOST_VM_INFO64_COUNT;
    vm_size_t page_size = 0;
    mach_port_t host = mach_host_self();
    kern_return_t result = host_statistics64(host, HOST_VM_INFO64, (host_info64_t)&stats, &count);
    if (result == KERN_SUCCESS) result = host_page_size(host, &page_size);
    kern_return_t release = mach_port_deallocate(mach_task_self(), host);
    if (result != KERN_SUCCESS || release != KERN_SUCCESS || page_size == 0) return -1;
    size_t length = sizeof(*physical);
    if (sysctlbyname("hw.memsize", physical, &length, 0, 0) != 0 || length != sizeof(*physical)) return -1;
    // Свободные страницы, освобождаемый файловый кэш и очищаемые страницы.
    // XNU: doc/vm/memorystatus_notify.md, раздел Memory Pressure.
    // https://github.com/apple-oss-distributions/xnu/blob/main/doc/vm/memorystatus_notify.md
    // host_statistics64 уже включает speculative_count в free_count.
    *available = ((uint64_t)stats.free_count + stats.external_page_count +
                  stats.purgeable_count) * (uint64_t)page_size;
    return 0;
}
static int uniedit_process_rss(int pid, uint64_t *rss) {
    struct proc_taskinfo info;
    int size = proc_pidinfo(pid, PROC_PIDTASKINFO, 0, &info, sizeof(info));
    if (size != sizeof(info)) return -1;
    *rss = info.pti_resident_size;
    return 0;
}
*/
import "C"

import (
	"context"
	"time"
)

// CollectMemory измеряет доступную память и суммарный RSS списка pids
// GUI/контролируемых workers под ctx через gate. Возвращает MemoryInfo
// с интервалом наблюдения либо ошибку аргументов/ОС/ErrMemoryUnknown;
// неподтверждённые данные нельзя использовать для допуска операции.
func CollectMemory(ctx context.Context, gate IOGate, pids []int) (MemoryInfo, error) {
	if ctx == nil || gate == nil || validatePIDs(pids) != nil {
		return MemoryInfo{}, ErrInvalid
	}
	started := time.Now()
	var available, physical C.uint64_t
	err := gate.Do(ctx, IOCall{Kind: SystemInfoCall}, func() error {
		if C.uniedit_host_memory(&available, &physical) != 0 {
			return ErrMemoryUnknown
		}
		return nil
	})
	if err != nil {
		return MemoryInfo{}, err
	}
	var rss uint64
	for _, pid := range pids {
		var value C.uint64_t
		err = gate.Do(ctx, IOCall{Kind: SystemInfoCall}, func() error {
			if C.uniedit_process_rss(C.int(pid), &value) != 0 {
				return ErrMemoryUnknown
			}
			return nil
		})
		if err != nil {
			return MemoryInfo{}, err
		}
		if uint64(value) > ^uint64(0)-rss {
			return MemoryInfo{}, ErrMemoryUnknown
		}
		rss += uint64(value)
	}
	if uint64(available) > uint64(physical) {
		return MemoryInfo{}, ErrMemoryUnknown
	}
	return MemoryInfo{AvailableBytes: uint64(available), PhysicalBytes: uint64(physical), RSSBytes: rss, ProcessCount: uint32(len(pids)), StartedAt: started, ObservedAt: time.Now(), Conservative: true}, nil
}
