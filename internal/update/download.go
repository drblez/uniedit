package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

var errDownloadStalled = errors.New("сервер перестал передавать установщик")

const downloadIdle = 25 * time.Second

// Installer владеет проверенным установщиком в отдельном временном каталоге.
// Вызывающий код удаляет каталог при отмене или передаёт его запущенному Setup.
type Installer struct {
	dir, path string
	candidate Candidate
}

// Download скачивает точный файл из выпуска в приватный временный каталог.
// Перенаправления разрешены только на HTTPS-сервер файлов GitHub Releases.
func (c Candidate) Download(ctx context.Context) (*Installer, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	url := "https://github.com/drblez/uniedit/releases/download/" + c.tag + "/" + installerName(c.tag)
	var failure error
	// При обрыве потока один раз открываем новое HTTPS-соединение с HTTP/1.1.
	for _, allowHTTP2 := range []bool{true, false} {
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		protocols.SetHTTP2(allowHTTP2)
		transport := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 10 * time.Second,
			ResponseHeaderTimeout: 20 * time.Second, Protocols: protocols}
		client := &http.Client{Transport: transport, CheckRedirect: installerRedirect}
		installer, err := c.download(ctx, client, url, createInstallerDir)
		transport.CloseIdleConnections()
		if err == nil {
			return installer, nil
		}
		failure = err
		var networkError net.Error
		if ctx.Err() != nil || !(errors.Is(err, errDownloadStalled) || errors.Is(err, io.EOF) ||
			errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &networkError) && networkError.Timeout()) {
			break
		}
	}
	return nil, failure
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
	attempt, cancel := context.WithCancel(ctx)
	defer cancel()
	request, err := http.NewRequestWithContext(attempt, http.MethodGet, url, nil)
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
	partial := installer.path + ".partial"
	file, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	idle := time.AfterFunc(downloadIdle, cancel)
	err = c.verify(installerReader{Reader: response.Body, idle: idle}, file)
	idle.Stop()
	if attempt.Err() != nil && ctx.Err() == nil {
		err = errDownloadStalled
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close(), ctx.Err()); err != nil {
		return nil, err
	}
	if err = os.Rename(partial, installer.path); err != nil {
		return nil, err
	}
	verified = true
	return installer, nil
}

// installerReader продлевает срок ожидания, пока сервер передаёт данные.
type installerReader struct {
	io.Reader
	idle *time.Timer
}

func (r installerReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.idle.Reset(downloadIdle)
	}
	return n, err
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
