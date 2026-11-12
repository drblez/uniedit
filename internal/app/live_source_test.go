package app

import (
	"git.drblez.ru/drblez/uniedit/internal/source"
	"testing"
)

// TestBrowseSourceAllowsAppendOnly проверяет наблюдаемую версию без файлового I/O;
// t проверяет, что послабление Browse не отменяет строгую проверку других операций.
func TestBrowseSourceAllowsAppendOnly(t *testing.T) {
	m := source.Metadata{Identity: source.FileIdentity{System: "Linux", VolumeID: 1, FileLow: 2}, Size: 100, Modified: source.Timestamp{Seconds: 1}, Regular: true, Volume: source.Btrfs, Permissions: source.Permissions{Readable: true}}
	expected := source.FileSource{Version: source.SourceVersion{Generation: 1, Identity: m.Identity, Size: m.Size, Modified: m.Modified}}
	for _, scenario := range []struct {
		name   string
		change func(*source.Metadata)
		want   bool
	}{
		{"same", func(*source.Metadata) {}, true},
		{"append", func(m *source.Metadata) { m.Size++; m.Modified.Seconds++ }, true},
		{"rewrite", func(m *source.Metadata) { m.Modified.Seconds++ }, false},
		{"truncate", func(m *source.Metadata) { m.Size-- }, false},
		{"replace", func(m *source.Metadata) { m.Identity.FileLow++ }, false},
		{"denied", func(m *source.Metadata) { m.Size++; m.Permissions.Readable = false }, false},
		{"symlink", func(m *source.Metadata) { m.Size++; m.LinksFollowed = true }, false},
		{"virtual", func(m *source.Metadata) { m.Size++; m.Volume = source.VirtualVolume }, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			actual := m
			scenario.change(&actual)
			if got := observedBrowseSource(expected, actual); got != scenario.want {
				t.Fatal(got, scenario.want)
			}
		})
	}
	m.Size++
	if observedSource(expected, m) {
		t.Fatal("strict snapshot admitted append")
	}
}
