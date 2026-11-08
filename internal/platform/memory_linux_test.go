//go:build linux

package platform

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestLinuxMemoryReadsActualOSAndOwnRSSWithAllCallsGated(t *testing.T) {
	gate := &recordingGate{}
	info, err := CollectMemory(context.Background(), gate, []int{os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	if info.PhysicalBytes == 0 || info.RSSBytes == 0 || info.AvailableBytes > info.PhysicalBytes || info.ProcessCount != 1 || info.StartedAt.IsZero() || info.ObservedAt.Before(info.StartedAt) {
		t.Fatal(info)
	}
	if len(gate.active) != 0 {
		t.Fatal("дескрипторы метаданных не освобождены", gate.active)
	}
	gate.deny = ReadCall
	if _, err = CollectMemory(context.Background(), gate, []int{os.Getpid()}); !errors.Is(err, context.Canceled) {
		t.Fatal("метаданные прочитаны без permit", err)
	}
}
func TestMemoryMetadataParsingRejectsUnknownAndOverflow(t *testing.T) {
	for _, input := range []string{"MemAvailable: 42 MB\n", "MemAvailable: 18446744073709551615 kB\n", "not available"} {
		if _, err := meminfoValue([]byte(input), "MemAvailable"); err == nil {
			t.Fatal("неподтверждённая величина принята", input)
		}
	}
	if err := validatePIDs([]int{1, 1}); err == nil {
		t.Fatal("RSS посчитан дважды")
	}
}
