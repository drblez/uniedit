//go:build linux || darwin

package platform

import "math"

func checkedBytes(count, unit uint64) (uint64, error) {
	if unit == 0 || count > math.MaxUint64/unit {
		return 0, ErrMemoryUnknown
	}
	return count * unit, nil
}
