package platform

import (
	"errors"
	"math"
	"time"
)

var ErrMemoryUnknown = errors.New("ресурс памяти не подтверждён средствами ОС")

type MemoryInfo struct {
	AvailableBytes, RSSBytes, PhysicalBytes uint64
	ProcessCount                            uint32
	StartedAt, ObservedAt                   time.Time
	Conservative                            bool
}
type MemoryArgs struct{ PIDs []int }

func validatePIDs(pids []int) error {
	if len(pids) == 0 || len(pids) > 5 {
		return ErrInvalid
	}
	seen := make(map[int]bool)
	for _, pid := range pids {
		if pid <= 0 || int64(pid) > math.MaxInt32 || seen[pid] {
			return ErrInvalid
		}
		seen[pid] = true
	}
	return nil
}
func checkedBytes(count, unit uint64) (uint64, error) {
	if unit == 0 || count > math.MaxUint64/unit {
		return 0, ErrMemoryUnknown
	}
	return count * unit, nil
}
