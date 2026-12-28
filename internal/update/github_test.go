package update

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckSelectsVersionAndVerifiedInstaller(t *testing.T) {
	installer := func(tag string, draft bool) release {
		name := "UniEdit-" + tag[1:] + "-windows-amd64-setup.exe"
		file := asset{Name: name, State: "uploaded", Size: 100, Digest: "sha256:" + strings.Repeat("ab", 32)}
		sum := file
		sum.Name += ".sha256"
		return release{Tag: tag, Draft: draft, Prerelease: strings.Contains(tag, "-"), Assets: []asset{file, sum}}
	}
	missingChecksum := installer("v2.0.0", false)
	missingChecksum.Assets = missingChecksum.Assets[:1]
	badDigest := installer("v4.0.0", false)
	badDigest.Assets[0].Digest = "sha256:" + strings.Repeat("?", 64)
	releases := []release{
		installer("v0.1.0-preview.7.9", false), installer("v3.0.0", true),
		installer("v1.1.0-preview.10", false), installer("v1.1.0-preview.9", false), installer("v1.0.0", false),
		installer("v1.0.0-preview.7.10", false), missingChecksum, badDigest,
	}
	body, err := json.Marshal(releases)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.String() != releasesURL || r.Header.Get("Authorization") != "" {
			t.Errorf("неверный запрос: %s %s", r.Method, r.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	for _, scenario := range []struct{ installed, want string }{
		{"0.1.0-preview.7.8", "v1.1.0-preview.10"},
		{"0.1.0", "v1.0.0"},
		{"1.0.0", ""},
		{"9.0.0", ""},
	} {
		got, err := check(context.Background(), client, releasesURL, scenario.installed)
		if err != nil || got.Tag() != scenario.want {
			t.Errorf("версия %s: получено %q, ожидалось %q, ошибка %v", scenario.installed, got.Tag(), scenario.want, err)
		}
	}
}

func TestCheckRejectsInvalidResponses(t *testing.T) {
	for _, scenario := range []struct {
		status int
		body   string
	}{
		{http.StatusForbidden, "[]"},
		{http.StatusOK, "{"},
		{http.StatusOK, "null"},
		{http.StatusOK, strings.Repeat(" ", maxResponse) + "[]"},
	} {
		client := &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: scenario.status, Body: io.NopCloser(strings.NewReader(scenario.body))}, nil
		})}
		if candidate, err := check(context.Background(), client, releasesURL, "0.1.0"); candidate.Tag() != "" || err == nil {
			t.Errorf("ответ принят: %q, %v", candidate.Tag(), err)
		}
	}
}
