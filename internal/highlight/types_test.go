package highlight

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"

	"git.drblez.ru/drblez/uniedit/internal/source"
)

type verifier struct {
	calls int
	fail  bool
}

func (v *verifier) Verify(context.Context, ArtifactRef) error {
	v.calls++
	if v.fail {
		return ErrInvalid
	}
	return nil
}
func manifestFor(t *testing.T) Manifest {
	t.Helper()
	key, err := RootKey(7, 3, JSON)
	if err != nil {
		t.Fatal(err)
	}
	ref := func(id, bytes uint64) ArtifactRef {
		return ArtifactRef{ID: id, Generation: 1, Bytes: bytes, SHA256: sha256.Sum256([]byte{byte(id)})}
	}
	return Manifest{GenerationID: 1, Key: key, Length: 99, Styles: ref(1, 99), LineStates: ref(2, 12), FoldLevels: ref(3, 12), FullPass: true, Folded: true}
}
func TestDraftAndUnverifiedArtifactsNeverBecomeReady(t *testing.T) {
	manifest := manifestFor(t)
	generation, err := NewGeneration(1, manifest.Key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = generation.ReadyFor(manifest.Key); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	if err = generation.Publish(VerifiedManifest{}); err == nil {
		t.Fatal("непроверенный manifest опубликован")
	}
	verify := &verifier{}
	sealed, err := VerifyManifest(context.Background(), manifest, verify)
	if err != nil {
		t.Fatal(err)
	}
	if verify.calls != 3 {
		t.Fatal(verify.calls)
	}
	if err = generation.Publish(sealed); err != nil {
		t.Fatal(err)
	}
	result, err := generation.ReadyFor(manifest.Key)
	if err != nil || result.CommittedLength != 99 || result.State != Ready {
		t.Fatal(result, err)
	}
	other := manifest.Key
	other.Revision++
	if _, err = generation.ReadyFor(other); !errors.Is(err, ErrStale) {
		t.Fatal("старый цвет отдан новому root", err)
	}
}
func TestDisabledGenerationCannotRetryImplicitly(t *testing.T) {
	manifest := manifestFor(t)
	generation, _ := NewGeneration(1, manifest.Key)
	sealed, _ := VerifyManifest(context.Background(), manifest, &verifier{})
	if err := generation.Disable(MemoryPressure); err != nil {
		t.Fatal(err)
	}
	if err := generation.Publish(sealed); !errors.Is(err, ErrTerminal) {
		t.Fatal(err)
	}
	snapshot := generation.Snapshot()
	if snapshot.State != Disabled || snapshot.DisableReason != MemoryPressure || snapshot.CommittedLength != 0 {
		t.Fatal(snapshot)
	}
	if snapshot.StatusText() != "Подсветка отключена: недостаточно памяти" {
		t.Fatal(snapshot.StatusText())
	}
	next, err := NewGeneration(2, manifest.Key)
	if err != nil || next.Snapshot().State != Draft {
		t.Fatal(err)
	}
}
func TestMalformedIncompleteAndStaleManifestsAreRejected(t *testing.T) {
	for _, change := range []func(*Manifest){
		func(m *Manifest) { m.FullPass = false }, func(m *Manifest) { m.Folded = false },
		func(m *Manifest) { m.Styles.Bytes-- }, func(m *Manifest) { m.LineStates.Bytes++ },
		func(m *Manifest) { m.Styles.SHA256 = [32]byte{} }, func(m *Manifest) { m.FoldLevels.ID = m.Styles.ID },
	} {
		m := manifestFor(t)
		change(&m)
		if _, err := VerifyManifest(context.Background(), m, &verifier{}); err == nil {
			t.Fatal("malformed manifest принят", m)
		}
	}
	m := manifestFor(t)
	if _, err := VerifyManifest(context.Background(), m, &verifier{fail: true}); err == nil {
		t.Fatal("ошибка artifact проигнорирована")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := VerifyManifest(ctx, m, &verifier{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestLexKeyUsesOriginalRootOrSourceAndClosedConfiguration(t *testing.T) {
	root, err := RootKey(1, 2, XML)
	if err != nil {
		t.Fatal(err)
	}
	config, err := ConfigurationFor(XML)
	if err != nil {
		t.Fatal(err)
	}
	for _, property := range config.Properties {
		if property.Name == "lexer.xml.allow.scripts" && property.Value != "0" {
			t.Fatal("XML scripts включены")
		}
	}
	changed := root
	changed.PropertiesHash[0] ^= 1
	if changed.Validate() == nil {
		t.Fatal("свойства из документа приняты")
	}
	config.Properties[0].Value = "changed"
	again, _ := ConfigurationFor(XML)
	if again.Properties[0].Value == "changed" {
		t.Fatal("каталог доступен для мутации")
	}
	src := source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 4}, Size: 999}
	key, err := SourceKey(src, JSON)
	if err != nil || key.SourceVersion != src || key.RootID != 0 {
		t.Fatal(key, err)
	}
	key.RootID = 4
	key.Revision = 1
	if key.Validate() == nil {
		t.Fatal("две разные версии в одном ключе")
	}
}
func TestCommonThemeHasDistinctKeysValuesAndSeverityRoles(t *testing.T) {
	theme := DefaultTheme()
	if theme.ID == "" || theme.Version == 0 {
		t.Fatal(theme)
	}
	if RoleOf(JSON, 4) != Attribute || RoleOf(JSON, 2) != String || RoleOf(XML, 3) != Attribute {
		t.Fatal("каталоги расходятся")
	}
	for _, language := range []Language{JSON, XML, Log, Plain} {
		for style := uint8(0); style < 255; style++ {
			if !RoleOf(language, style).Valid() {
				t.Fatal(language, style)
			}
		}
	}
	for _, role := range []Role{PlainText, Keyword, String, Number, Comment, Operator, Tag, Attribute, ErrorRole, WarningRole, InfoRole, DebugRole} {
		if _, ok := theme.Appearance(role); !ok {
			t.Fatal(role)
		}
	}
	if RoleOf(Log, 1) != ErrorRole || RoleOf(Log, 2) != WarningRole || RoleOf(Log, 3) != InfoRole || RoleOf(Log, 4) != DebugRole {
		t.Fatal("severity roles потеряны")
	}
}
