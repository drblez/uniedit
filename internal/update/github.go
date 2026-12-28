// Package update ищет опубликованные установщики UniEdit в GitHub Releases.
package update

import (
	"context"
	"crypto/sha256"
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
	releasesURL      = "https://api.github.com/repos/drblez/uniedit/releases?per_page=100"
	maxResponse      = 4 << 20
	maxTagBytes      = 96
	maxInstallerSize = 256 << 20
)

// Candidate связывает проверенный тег с размером и дайджестом установщика.
type Candidate struct {
	tag    string
	size   int64
	digest [sha256.Size]byte
}

// Tag возвращает тег выпуска либо пустую строку, если обновления нет.
func (c Candidate) Tag() string { return c.tag }

// installerName возвращает ожидаемое имя установщика из процесса публикации.
func installerName(tag string) string {
	return "UniEdit-" + strings.TrimPrefix(tag, "v") + "-windows-amd64-setup.exe"
}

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

// Check возвращает установщик доступного Windows x64 обновления или нулевое значение.
// Единственный запрос идёт к публичному API GitHub без токена и перенаправлений.
func Check(ctx context.Context, installed string) (Candidate, error) {
	client := &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return check(ctx, client, releasesURL, installed)
}

// check ограничивает размер ответа и выбирает совместимый опубликованный выпуск.
func check(ctx context.Context, client *http.Client, endpoint, installed string) (Candidate, error) {
	current := "v" + installed
	if !validTag(current) {
		return Candidate{}, errors.New("неизвестная версия UniEdit")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Candidate{}, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "UniEdit-Update")
	response, err := client.Do(request)
	if err != nil {
		return Candidate{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Candidate{}, fmt.Errorf("GitHub Releases: HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		return Candidate{}, err
	}
	if len(data) > maxResponse {
		return Candidate{}, errors.New("ответ GitHub Releases превышает предел размера")
	}
	var releases []release
	if err = json.Unmarshal(data, &releases); err != nil {
		return Candidate{}, err
	}
	if releases == nil {
		return Candidate{}, errors.New("GitHub Releases вернул некорректный список выпусков")
	}
	best := current
	var selected Candidate
	stable := semver.Prerelease(current) == ""
	for _, candidate := range releases {
		if candidate.Draft || !validTag(candidate.Tag) || semver.Compare(candidate.Tag, best) <= 0 {
			continue
		}
		if stable && (candidate.Prerelease || semver.Prerelease(candidate.Tag) != "") {
			continue
		}
		name := installerName(candidate.Tag)
		digest, size := candidate.verifiedAsset(name)
		_, checksumSize := candidate.verifiedAsset(name + ".sha256")
		if size > 0 && size <= maxInstallerSize && checksumSize > 0 {
			best = candidate.Tag
			selected = Candidate{tag: best, size: size, digest: digest}
		}
	}
	return selected, nil
}

// validTag принимает только полную версию в формате тегов издателя.
func validTag(tag string) bool {
	return len(tag) <= maxTagBytes && semver.Canonical(tag) == tag && tag != ""
}

// verifiedAsset возвращает SHA-256 и размер опубликованного файла.
func (r release) verifiedAsset(name string) ([sha256.Size]byte, int64) {
	for _, file := range r.Assets {
		if file.Name != name || file.State != "uploaded" || file.Size <= 0 {
			continue
		}
		digest, found := strings.CutPrefix(file.Digest, "sha256:")
		if found && len(digest) == hex.EncodedLen(sha256.Size) {
			var decoded [sha256.Size]byte
			if _, err := hex.Decode(decoded[:], []byte(digest)); err == nil {
				return decoded, file.Size
			}
		}
	}
	return [sha256.Size]byte{}, 0
}
