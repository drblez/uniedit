//go:build linux

package platform

import (
	"golang.org/x/sys/unix"
	"testing"
)

func TestLinuxMountTypeUsesDeviceAndLongestComponentBoundary(t *testing.T) {
	data := []byte("20 1 8:1 / / rw - ext4 /dev/a rw\n21 20 8:1 /sub /mnt/data rw - ext3 /dev/a rw\n22 20 8:2 / /mnt/data/deep rw - ext4 /dev/b rw\n23 20 8:1 /sub /mnt/data\\040set rw - ext4 /dev/a rw\n")
	device := unix.Mkdev(8, 1)
	for _, test := range []struct{ path, want string }{{"/ordinary", "ext4"}, {"/mnt/data/a", "ext3"}, {"/mnt/database/a", "ext4"}, {"/mnt/data set/a", "ext4"}, {"/mnt/data/deep/a", "ext3"}} {
		got, err := linuxMountType(data, test.path, device)
		if err != nil || got != test.want {
			t.Fatal(test, got, err)
		}
	}
	if got, err := linuxMountType(data, "/a", unix.Mkdev(9, 9)); err != nil || got != "" {
		t.Fatal("чужой device принят", got, err)
	}
}
func TestLinuxMountPathRejectsNULInvalidAndPartialEscapes(t *testing.T) {
	for _, text := range []string{"/bad\\000path", "/bad\\12", "/bad\\xyz", "/bad\\999"} {
		if _, err := mountPath(text); err == nil {
			t.Fatal(text)
		}
	}
	if got, err := mountPath("/space\\040and\\134slash"); err != nil || got != "/space and\\slash" {
		t.Fatal(got, err)
	}
}
