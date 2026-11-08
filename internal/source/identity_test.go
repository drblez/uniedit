package source

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

type inspectorFunc func(context.Context, string) (Metadata, error)

func (inspect inspectorFunc) Inspect(ctx context.Context, path string) (Metadata, error) {
	return inspect(ctx, path)
}

func metadataForTest(t *testing.T) Metadata {
	t.Helper()
	return Metadata{CanonicalPath: filepath.Join(t.TempDir(), "Пример with spaces.txt"),
		Identity: FileIdentity{System: "Linux", VolumeID: 1, FileLow: 2}, Size: 4 << 30,
		Regular: true, Volume: Ext4, Permissions: Permissions{Readable: true, Writable: true}}
}

func TestIdentityDoesNotDependOnAliasPath(t *testing.T) {
	metadata := metadataForTest(t)
	inspector := inspectorFunc(func(context.Context, string) (Metadata, error) { return metadata, nil })
	options := OpenOptions{BasePath: filepath.Dir(metadata.CanonicalPath), Generation: 1}
	first, err := OpenFileSource(context.Background(), inspector, 1, "one.txt", options)
	if err != nil {
		t.Fatal(err)
	}
	second, err := OpenFileSource(context.Background(), inspector, 2, "two.txt", options)
	if err != nil || !first.Version.ObservedEqual(second.Version) || first.Path == second.Path {
		t.Fatalf("путь принят за идентичность файла: %v", err)
	}
	if strings.Contains(fmt.Sprintf("%+v %#v", first, first), "one.txt") {
		t.Fatal("диагностическое форматирование раскрыло путь")
	}
}

func TestSourceRejectsDevicesLinksAndDeniedRead(t *testing.T) {
	for _, change := range []func(*Metadata){
		func(meta *Metadata) { meta.Regular = false },
		func(meta *Metadata) { meta.LinksFollowed = true },
		func(meta *Metadata) { meta.Permissions.Readable = false },
		func(meta *Metadata) { meta.Volume = VirtualVolume },
	} {
		metadata := metadataForTest(t)
		change(&metadata)
		inspector := inspectorFunc(func(context.Context, string) (Metadata, error) { return metadata, nil })
		if _, err := OpenFileSource(context.Background(), inspector, 1, metadata.CanonicalPath, OpenOptions{Generation: 1}); err == nil {
			t.Fatal("небезопасный источник принят")
		}
	}
}

func TestCanonicalSymlinkCannotEscapeSelectedTree(t *testing.T) {
	metadata := metadataForTest(t)
	root := filepath.Join(filepath.Dir(metadata.CanonicalPath), "selected")
	metadata.LinksFollowed = true
	inspector := inspectorFunc(func(context.Context, string) (Metadata, error) { return metadata, nil })
	_, err := OpenFileSource(context.Background(), inspector, 1, filepath.Join(root, "link.txt"),
		OpenOptions{ScopeRoot: root, AllowSymlinks: true, Generation: 1})
	if !errors.Is(err, ErrOutsideScope) {
		t.Fatal(err)
	}
}

func TestPathsNeverBecomeShellOrURL(t *testing.T) {
	base := t.TempDir()
	name := "test; $(not-a-command) ' Привет.txt"
	if path, err := NormalizePath(base, name); err != nil || path != filepath.Join(base, name) {
		t.Fatalf("искажён допустимый путь: %q %v", path, err)
	}
	for _, path := range []string{"", "https://example.invalid/x", "file:///tmp/x", "bad\x00name", `\\server\share\file`, "\xff"} {
		if _, err := NormalizePath(base, path); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("небезопасный путь принят: %q", path)
		}
	}
}

func TestHashEnrichmentIsNotChangeOrCAS(t *testing.T) {
	version := SourceVersion{Generation: 1, Identity: FileIdentity{System: "Linux", FileLow: 2}, Size: 10}
	other := version
	other.HasFullHash = true
	other.FullHash[0] = 1
	if !version.ObservedEqual(other) {
		t.Fatal("получение хеша изменило наблюдаемую версию")
	}
	version.HasFullHash = true
	version.FullHash[0] = 2
	if version.ObservedEqual(other) {
		t.Fatal("различающиеся известные хеши не замечены")
	}
}

func TestCancelledInspectionNeverStarts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	inspector := inspectorFunc(func(context.Context, string) (Metadata, error) {
		t.Fatal("инспектор вызван после Cancel")
		return Metadata{}, nil
	})
	_, err := OpenFileSource(ctx, inspector, 1, filepath.Join(t.TempDir(), "file"), OpenOptions{Generation: 1})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestSafeSaveRequiresSingleKnownLinkOnSupportedLocalVolume(t *testing.T) {
	for _, profile := range []struct {
		system string
		volume VolumeType
	}{{"Linux", Ext4}, {"Windows", NTFS}, {"Darwin", APFS}} {
		file := FileSource{Version: SourceVersion{Generation: 1, Identity: FileIdentity{System: profile.system, FileLow: 1}}, Volume: profile.volume, Permissions: Permissions{Readable: true, Writable: true}, LinkCount: 1}
		if !file.SupportsSafeSave() {
			t.Fatal(profile)
		}
		for _, links := range []uint64{0, 2, 100} {
			file.LinkCount = links
			if file.SupportsSafeSave() {
				t.Fatal("hardlink/неизвестное число links получили Save-in-place", profile, links)
			}
		}
	}
}
