package update

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDownloadVerifiesAndCleansPartialInstaller(t *testing.T) {
	const payload = "test installer"
	update := Candidate{tag: "v1.0.0", size: int64(len(payload)), digest: sha256.Sum256([]byte(payload))}
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"verified", payload, true},
		{"tampered", "Test installer", false},
		{"truncated", "test", false},
		{"extra data", payload + "!", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			dir := filepath.Join(t.TempDir(), "download")
			installer, err := update.download(context.Background(), client, "https://github.com/test", func() (string, error) {
				return dir, os.Mkdir(dir, 0700)
			})
			if !tc.ok {
				if err == nil || installer != nil {
					t.Fatal("недостоверный установщик принят")
				}
				if _, statErr := os.Stat(dir); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("остался каталог частичной загрузки: %v", statErr)
				}
				return
			}
			if err != nil || installer == nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(installer.path)
			if err != nil || string(data) != payload {
				t.Fatal("проверенный файл не сохранён", err)
			}
			if err = installer.Discard(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInstallerRedirectRequiresGitHubHTTPS(t *testing.T) {
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"https://release-assets.githubusercontent.com/file", true},
		{"http://release-assets.githubusercontent.com/file", false},
		{"https://release-assets.githubusercontent.com.example/file", false},
		{"https://user@release-assets.githubusercontent.com/file", false},
	} {
		request, err := http.NewRequest(http.MethodGet, tc.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = installerRedirect(request, nil); (err == nil) != tc.ok {
			t.Errorf("перенаправление %s: %v", tc.url, err)
		}
	}
}
