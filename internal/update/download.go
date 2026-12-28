package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Installer владеет проверенным установщиком в отдельном временном каталоге.
// Вызывающий код удаляет каталог при отмене или передаёт его запущенному Setup.
type Installer struct {
	dir, path string
	candidate Candidate
}

// Download скачивает точный файл из выпуска в приватный временный каталог.
// Перенаправления разрешены только на HTTPS-сервер файлов GitHub Releases.
func (c Candidate) Download(ctx context.Context) (*Installer, error) {
	// Для крупных файлов CDN HTTP/1.1 избегает наблюдавшихся зависаний
	// потока HTTP/2. Проверка сертификата остаётся штатной.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 10 * time.Second, Protocols: protocols}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Minute, CheckRedirect: installerRedirect}
	url := "https://github.com/drblez/uniedit/releases/download/" + c.tag + "/" + installerName(c.tag)
	return c.download(ctx, client, url, createInstallerDir)
}

// installerRedirect разрешает только штатное перенаправление с GitHub на хранилище релизов.
func installerRedirect(request *http.Request, via []*http.Request) error {
	if len(via) >= 4 || request.URL.Scheme != "https" || request.URL.User != nil ||
		request.URL.Host != "release-assets.githubusercontent.com" {
		return errors.New("недопустимое перенаправление загрузки установщика")
	}
	return nil
}

// download ограничивает загрузку размером из метаданных и удаляет неполный результат.
func (c Candidate) download(ctx context.Context, client *http.Client, url string, createDir func() (string, error)) (*Installer, error) {
	if !validTag(c.tag) || c.size <= 0 || c.size > maxInstallerSize {
		return nil, errors.New("некорректные метаданные установщика")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "UniEdit-Update")
	request.Header.Set("Accept-Encoding", "identity")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("загрузка установщика: HTTP %d", response.StatusCode)
	}
	if encoding := response.Header.Get("Content-Encoding"); encoding != "" && encoding != "identity" {
		return nil, errors.New("неожиданное кодирование установщика")
	}
	if response.ContentLength >= 0 && response.ContentLength != c.size {
		return nil, errors.New("размер установщика отличается от опубликованного")
	}
	dir, err := createDir()
	if err != nil {
		return nil, err
	}
	installer := &Installer{dir: dir, path: filepath.Join(dir, installerName(c.tag)), candidate: c}
	verified := false
	defer func() {
		if !verified {
			_ = installer.Discard()
		}
	}()
	file, err := os.OpenFile(installer.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	if err = c.verify(response.Body, file); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close(), ctx.Err()); err != nil {
		return nil, err
	}
	verified = true
	return installer, nil
}

// verify копирует не более опубликованного размера плюс один байт и сверяет SHA-256.
func (c Candidate) verify(input io.Reader, output io.Writer) error {
	digest := sha256.New()
	written, err := io.Copy(io.MultiWriter(output, digest), io.LimitReader(input, c.size+1))
	if err != nil {
		return err
	}
	if written != c.size || !bytes.Equal(digest.Sum(nil), c.digest[:]) {
		return errors.New("размер или SHA-256 установщика не совпадает с выпуском")
	}
	return nil
}

// Discard удаляет временный установщик, если Setup ещё не запущен.
func (i *Installer) Discard() error {
	if i == nil {
		return nil
	}
	return os.RemoveAll(i.dir)
}
