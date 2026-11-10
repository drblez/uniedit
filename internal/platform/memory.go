package platform

import (
	"errors"
	"math"
	"time"
)

// ErrMemoryUnknown — ресурс памяти не подтверждён средствами ОС.
var ErrMemoryUnknown = errors.New("ресурс памяти не подтверждён средствами ОС")

// MemoryInfo содержит AvailableBytes с учётом ограничений ОС, суммарный
// RSSBytes и PhysicalBytes, ProcessCount наблюдённых процессов, StartedAt/
// ObservedAt интервала измерения и Conservative при консервативной оценке.
// Устаревшие данные нельзя считать подтверждением admission.
type MemoryInfo struct {
	AvailableBytes, RSSBytes, PhysicalBytes uint64
	ProcessCount                            uint32
	StartedAt, ObservedAt                   time.Time
	Conservative                            bool
}

// MemoryArgs перечисляет PIDs GUI и его контролируемых workers: от одного
// до пяти уникальных положительных PID, без произвольного процесса наблюдения.
type MemoryArgs struct{ PIDs []int }

// validatePIDs проверяет закрытый размер списка, положительные signed-32 PID и отсутствие повторов.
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
