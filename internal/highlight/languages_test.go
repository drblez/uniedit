package highlight

import "testing"

// TestLanguageDetectionAndSelection проверяет выбор без привязки к расширению.
func TestLanguageDetectionAndSelection(t *testing.T) {
	for path, want := range map[string]Language{"main.go": Go, "CODE.CPP": CPP, "types.ts": JavaScript, "script.py": Python, "schema.sql": SQL, "Makefile": Makefile, "a.YML": YAML, "a.md": Markdown, "plain.txt": Plain, "a.json": JSON, "a.xhtml": XML, "a.html": HTML} {
		if got := DetectLanguage(path); got != want {
			t.Fatalf("%s: %s вместо %s", path, got, want)
		}
	}
	for id := uint8(0); id < 20; id++ {
		language, err := LanguageFromID(id)
		if err != nil {
			t.Fatal(err)
		}
		actual, err := language.ID()
		if err != nil || actual != id {
			t.Fatal(language, actual, err)
		}
		if id >= 2 {
			key, err := RootKey(1, 1, language)
			if err != nil {
				t.Fatal(language, err)
			}
			if err := (BaselineRequest{OperationID: 1, GenerationID: 1, Key: key, PageBytes: 17, CacheBytes: 256 << 10}).Validate(); err != nil {
				t.Fatal(language, err)
			}
		}
	}
	if _, err := LanguageFromID(255); err == nil {
		t.Fatal("принят неизвестный язык")
	}
}
