// Package launch передаёт только запросы открытия владельцу Windows-профиля.
// Файлы и registry открывает обычный desktop/worker pipeline после приёма.
package launch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"

	"git.drblez.ru/drblez/uniedit/internal/source"
)

const maxRequestBytes = 256 << 10 // Верхняя граница одного bootstrap сообщения.

var (
	// ErrRequest означает неверный или слишком большой запрос; пути в ошибку не входят.
	ErrRequest = errors.New("недопустимый запрос открытия")
	// ErrTransport означает неподтверждённую передачу; второй сеанс запускать нельзя.
	ErrTransport = errors.New("не удалось передать запрос работающему UniEdit")
)

// Request содержит абсолютные Paths и флаги только этого запуска.
// Пустые Paths означают активацию существующего окна; содержимое файлов не передаётся.
type Request struct {
	// Paths — owned список абсолютных очищенных локальных UTF-8 путей без NUL.
	// Пустой список только активирует окно; JSON всего запроса не превышает 256 КиБ.
	Paths []string `json:"paths"`
	// ReadOnly запрещает правки каждого вновь открываемого файла этого запроса;
	// повторное открытие identity сохраняет прежний режим существующей вкладки.
	ReadOnly bool `json:"read_only"`
	// Browse запрашивает просмотр без автономной edit-копии для новых вкладок;
	// не переводит уже открытую dirty вкладку в другой режим.
	Browse bool `json:"browse"`
}

// Absolute возвращает owned запрос с путями относительно base без файлового I/O.
// base должен быть абсолютным; неверный путь или размер возвращает ErrRequest.
func (r Request) Absolute(base string) (Request, error) {
	if !filepath.IsAbs(base) {
		return Request{}, ErrRequest
	}
	r.Paths = append([]string(nil), r.Paths...)
	for i, path := range r.Paths {
		p, err := source.NormalizePath(base, path)
		if err != nil {
			return Request{}, ErrRequest
		}
		r.Paths[i] = p
	}
	if _, err := encode(r); err != nil {
		return Request{}, err
	}
	return r, nil
}

// validate проверяет только локальный абсолютный синтаксис; права проверяет worker.
func validate(r Request) error {
	for _, p := range r.Paths {
		clean, err := source.NormalizePath("", p)
		if err != nil || !filepath.IsAbs(p) || clean != p {
			return ErrRequest
		}
	}
	return nil
}

// encode создаёт ограниченный JSON сообщения схемы 1, без произвольных аргументов CLI.
func encode(r Request) ([]byte, error) {
	if err := validate(r); err != nil {
		return nil, err
	}
	b, err := json.Marshal(r)
	if err != nil || len(b) > maxRequestBytes {
		return nil, ErrRequest
	}
	return b, nil
}

// decode не принимает неизвестные поля, последующие JSON значения и неверные пути.
func decode(b []byte) (Request, error) {
	var r Request
	if len(b) == 0 || len(b) > maxRequestBytes {
		return r, ErrRequest
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return r, ErrRequest
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil {
		return Request{}, ErrRequest
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Request{}, ErrRequest
	}
	return r, validate(r)
}

// Server владеет одной goroutine, локальным endpoint и каналом запросов без буфера.
// Close отменяет ожидающий I/O и ждёт завершения владельца; nil Server допустим на Unix.
type Server struct {
	// requests передаёт owned batch одному desktop-получателю без буферизации.
	requests chan Request
	// stop отменяет ожидающий I/O и заблокированную передачу batch.
	stop context.CancelFunc
	// done закрывается после завершения goroutine и освобождения pipe.
	done    chan struct{}
	failure error // Записывается только до close(done), читается после ожидания.
}

// Requests возвращает канал принятых запросов либо nil для отсутствующего Server.
// Получатель обязан продолжать обслуживать его до Close; файлового I/O здесь нет.
func (s *Server) Requests() <-chan Request {
	if s == nil {
		return nil
	}
	return s.requests
}

// Close останавливает transport и ждёт освобождения его handles.
// Повторный вызов безопасен; результат не содержит путей или текста запроса.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.stop()
	<-s.done
	return s.failure
}
