package platform

import (
	"context"
	"math"
	"sync"
	"time"
)

// DiskSpace сообщает AvailableBytes, CapacityBytes и ObservedAt измерения
// того же тома, где будет записываться следующий рабочий шаг.
type DiskSpace struct {
	AvailableBytes, CapacityBytes uint64
	ObservedAt                    time.Time
}

// DiskPolicy задаёт неприкосновенные ReserveBytes и MaxSnapshotAge
// подтверждённого измерения диска, не более двух секунд.
type DiskPolicy struct {
	ReserveBytes   uint64
	MaxSnapshotAge time.Duration
}

// DiskGovernor сериализует claims диска; reserved — сумма живых резервов,
// nextID не повторяется. Резерв не гарантирует успех Write/Sync.
type DiskGovernor struct {
	mu       sync.Mutex
	policy   DiskPolicy
	reserved uint64
	claims   map[uint64]uint64
	nextID   uint64
}

// NewDiskGovernor создаёт управление резервами с policy. Возвращает
// новый governor либо ErrInvalid для возраста измерения вне (0, 2 с].
func NewDiskGovernor(policy DiskPolicy) (*DiskGovernor, error) {
	if policy.MaxSnapshotAge <= 0 || policy.MaxSnapshotAge > 2*time.Second {
		return nil, ErrInvalid
	}
	return &DiskGovernor{policy: policy, claims: make(map[uint64]uint64), nextID: 1}, nil
}

// Reserve не даёт гарантии записи: каждый Write/Sync/Close всё равно проверяется.
// Постоянного максимума размера файла/истории здесь нет; проверяется следующий шаг.
func (g *DiskGovernor) Reserve(ctx context.Context, space DiskSpace, bytes uint64, now time.Time) (*DiskLease, error) {
	if ctx == nil || bytes == 0 {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if space.ObservedAt.IsZero() || now.Before(space.ObservedAt) || now.Sub(space.ObservedAt) > g.policy.MaxSnapshotAge || space.AvailableBytes > space.CapacityBytes {
		return nil, ErrStaleSpace
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	available := space.AvailableBytes
	for _, value := range []uint64{g.policy.ReserveBytes, g.reserved, bytes} {
		if value > available {
			return nil, ErrDiskSpace
		}
		available -= value
	}
	// Это число одновременно готовящихся рабочих шагов, не число документов.
	if len(g.claims) >= 32 || g.nextID == math.MaxUint64 {
		return nil, ErrDiskSpace
	}
	id := g.nextID
	g.nextID++
	g.claims[id] = bytes
	g.reserved += bytes
	return &DiskLease{owner: g, id: id}, nil
}

// DiskLease удерживает claim своего owner до Release; освобождение
// резерва не объявляет байты свободными в ОС.
type DiskLease struct {
	owner *DiskGovernor
	id    uint64
}

// Release вызывается после нового измерения перед следующей записью либо отмены
// ещё не начатого шага. Освободившийся резерв не объявляется свободным местом ОС.
func (lease *DiskLease) Release() {
	g := lease.owner
	g.mu.Lock()
	defer g.mu.Unlock()
	if bytes, ok := g.claims[lease.id]; ok {
		g.reserved -= bytes
		delete(g.claims, lease.id)
	}
}

// CanDeleteCache возвращает true только для корректного CacheObject name
// при pinned=false и confirmed=true физическом завершении владельцев.
// Не удаляет файлы и не разрешает удалять recovery/WAL/export metadata.
func CanDeleteCache(name ObjectName, pinned, confirmed bool) bool {
	return name.Validate() == nil && name.Kind == CacheObject && !pinned && confirmed
}
