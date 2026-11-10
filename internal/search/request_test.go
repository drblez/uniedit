package search

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// candidateWalker возвращает заданные элементы без доступа к реальным файлам.
type candidateWalker struct{ candidates []Candidate }

// Walk сохраняет порядок и прекращает перечисление после ошибки visit.
func (w candidateWalker) Walk(_ context.Context, _ string, _ bool, visit func(Candidate) error) error {
	for _, candidate := range w.candidates {
		if err := visit(candidate); err != nil {
			return err
		}
	}
	return nil
}

// TestDirectoryQueryHashSurvivesSnapshot проверяет каноничность пустого списка
// версий: фиксация запроса не должна делать собственный store чужим запросу.
func TestDirectoryQueryHashSurvivesSnapshot(t *testing.T) {
	request := SearchRequest{ID: 1, Pattern: "ERROR", Scope: DirectoryScope, Directory: t.TempDir()}
	format := document.Format{Encoding: document.UTF8, InsertionEOL: document.LF}
	before, err := QueryHash(request, format)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := request.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	after, err := QueryHash(snapshot, format)
	if err != nil || before != after {
		t.Fatal(before, after, err)
	}
}

// TestDirectoryEncodingIsFrozenAndChangesQueryHash проверяет явный codec при
// Snapshot и запрещает продолжение старого запроса с другой интерпретацией bytes.
func TestDirectoryEncodingIsFrozenAndChangesQueryHash(t *testing.T) {
	format := document.Format{Encoding: document.CP1251, InsertionEOL: document.LF}
	request := SearchRequest{ID: 1, Pattern: "ERROR", Scope: DirectoryScope, Directory: t.TempDir(), DirectoryFormat: &format}
	snapshot, err := request.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	before, err := QueryHash(snapshot, format)
	if err != nil {
		t.Fatal(err)
	}
	format.Encoding = document.CP866
	after, err := QueryHash(request, *snapshot.DirectoryFormat)
	if err != nil || before == after || snapshot.DirectoryFormat.Encoding != document.CP1251 {
		t.Fatal(before, after, err)
	}
}

// TestRepeatUsesNewIdentityAndFreshRoot проверяет независимый повтор старого
// набора: исходный snapshot сохраняется, новый использует свежую ревизию буфера.
func TestRepeatUsesNewIdentityAndFreshRoot(t *testing.T) {
	request := SearchRequest{ID: 1, Pattern: "ERROR", Scope: CurrentScope, Versions: []SearchVersion{{DocumentID: 1, RootID: 1, Revision: 1}}}
	versions := []SearchVersion{{DocumentID: 1, RootID: 2, Revision: 2}}
	repeated, err := request.Repeat(2, versions)
	if err != nil || repeated.ID != 2 || repeated.Versions[0].RootID != 2 || request.ID != 1 || request.Versions[0].RootID != 1 {
		t.Fatal(request, repeated, err)
	}
	versions[0].Revision = 3
	if repeated.Versions[0].Revision != 2 {
		t.Fatal("новая область не закреплена")
	}
	if _, err = request.Repeat(1, versions); err == nil {
		t.Fatal("повтор использовал старый ID")
	}
}

// TestSearchRequestSnapshotsAndScope проверяет различие буфера/диска и отделение
// версий от последующего изменения списка вкладок, без обязательного индекса.
func TestSearchRequestSnapshotsAndScope(t *testing.T) {
	version := source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 1}, Size: 100}
	request := SearchRequest{ID: 1, Pattern: "ERROR", Scope: CurrentScope, Versions: []SearchVersion{{DocumentID: 2, RootID: 3, Revision: 4, Source: &version}}}
	snapshot, err := request.Snapshot()
	if err != nil || snapshot.CallBudget() != 30*time.Second {
		t.Fatal(err)
	}
	request.Versions[0].Revision = 99
	version.Size = 999
	if snapshot.Versions[0].Revision != 4 || snapshot.Versions[0].Source.Size != 100 {
		t.Fatal(snapshot)
	}
	count := 0
	err = PlanArea(t.Context(), snapshot, nil, func(target SearchTarget) error {
		count++
		if target.Path != "" || target.Version.RootID != 3 || target.Version.Revision != 4 {
			t.Fatal(target)
		}
		return nil
	}, func(SkippedFile) error { t.Fatal("skip буфера"); return nil })
	if err != nil || count != 1 {
		t.Fatal(count, err)
	}
	request.Scope, request.Directory = DirectoryScope, t.TempDir()
	if request.Validate() == nil {
		t.Fatal("дисковая область приняла buffer snapshots")
	}
}

// TestDirectoryPlanSkipsLinksAndAccessFailures проверяет безопасный потоковый
// план, callback ошибки и отклонение ответа за границами выбранного каталога.
func TestDirectoryPlanSkipsLinksAndAccessFailures(t *testing.T) {
	root := t.TempDir()
	request := SearchRequest{ID: 1, Pattern: "ERROR", Scope: DirectoryScope, Directory: root, Recursive: true}
	version := source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 1}}
	walker := candidateWalker{[]Candidate{
		{Path: filepath.Join(root, "a"), Version: version},
		{Path: filepath.Join(root, "link"), Link: true},
		{Path: filepath.Join(root, "denied"), Error: errors.New("denied")},
		{Path: filepath.Join(root, "nested", "b"), Version: version},
	}}
	var targets []SearchTarget
	var skips []SkippedFile
	err := PlanArea(t.Context(), request, walker, func(target SearchTarget) error { targets = append(targets, target); return nil }, func(skip SkippedFile) error { skips = append(skips, skip); return nil })
	if err != nil || len(targets) != 2 || len(skips) != 2 || targets[0].Version.RootID != 0 || targets[0].Version.Source == nil || skips[0].Reason != "SymlinkSkipped" {
		t.Fatal(targets, skips, err)
	}
	stop := errors.New("stop")
	if err = PlanArea(t.Context(), request, walker, func(SearchTarget) error { return stop }, func(SkippedFile) error { return nil }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	outside := candidateWalker{[]Candidate{{Path: filepath.Join(root, "..", "outside"), Version: version}}}
	if err = PlanArea(t.Context(), request, outside, func(SearchTarget) error { t.Fatal("outside"); return nil }, func(SkippedFile) error { return nil }); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}
