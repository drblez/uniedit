// Package update ищет опубликованные установщики UniEdit в GitHub Releases.
package update

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const (
	releasesURL = "https://api.github.com/repos/drblez/uniedit/releases?per_page=100"
	maxResponse = 4 << 20
	maxTagBytes = 96
)

type release struct {
	Tag        string  `json:"tag_name"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []asset `json:"assets"`
}

type asset struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

// Check возвращает тег доступного Windows x64 обновления или пустую строку.
// Единственный запрос идёт к публичному API GitHub без токена и перенаправлений.
func Check(ctx context.Context, installed string) (string, error) {
	client := &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return check(ctx, client, releasesURL, installed)
}

// check ограничивает размер ответа и выбирает совместимый опубликованный выпуск.
func check(ctx context.Context, client *http.Client, endpoint, installed string) (string, error) {
	current := "v" + installed
	if !validTag(current) {
		return "", errors.New("неизвестная версия UniEdit")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "UniEdit-Update")
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub Releases: HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxResponse {
		return "", errors.New("ответ GitHub Releases превышает предел размера")
	}
	var releases []release
	if err = json.Unmarshal(data, &releases); err != nil {
		return "", err
	}
	if releases == nil {
		return "", errors.New("GitHub Releases вернул некорректный список выпусков")
	}
	best := current
	stable := semver.Prerelease(current) == ""
	for _, candidate := range releases {
		if candidate.Draft || !validTag(candidate.Tag) || semver.Compare(candidate.Tag, best) <= 0 {
			continue
		}
		if stable && (candidate.Prerelease || semver.Prerelease(candidate.Tag) != "") {
			continue
		}
		name := "UniEdit-" + candidate.Tag[1:] + "-windows-amd64-setup.exe"
		if candidate.hasAsset(name) && candidate.hasAsset(name+".sha256") {
			best = candidate.Tag
		}
	}
	if best == current {
		return "", nil
	}
	return best, nil
}

// validTag принимает только полную версию в формате тегов издателя.
func validTag(tag string) bool {
	return len(tag) <= maxTagBytes && semver.Canonical(tag) == tag && tag != ""
}

// hasAsset требует загруженный файл с SHA-256, подтверждённым GitHub Releases.
func (r release) hasAsset(name string) bool {
	for _, file := range r.Assets {
		if file.Name != name || file.State != "uploaded" || file.Size <= 0 {
			continue
		}
		digest, found := strings.CutPrefix(file.Digest, "sha256:")
		if found && len(digest) == 64 {
			if _, err := hex.DecodeString(digest); err == nil {
				return true
			}
		}
	}
	return false
}
