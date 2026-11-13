//go:build windows

package launch

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const exchangeTimeout = 30 * time.Second // Включает старт основного UI и backpressure.

// pipeName отделяет пользователей и профили; в имени нет пользовательских путей.
func pipeName(profile string) (*uint16, *windows.SECURITY_DESCRIPTOR, error) {
	if !filepath.IsAbs(profile) {
		return nil, nil, ErrRequest
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, ErrTransport
	}
	sid := user.User.Sid.String()
	hash := sha256.Sum256([]byte(sid + "\x00" + strings.ToLower(filepath.Clean(profile))))
	name, err := windows.UTF16PtrFromString(`\\.\pipe\UniEdit-launch-v1-` + hex.EncodeToString(hash[:]))
	if err != nil {
		return nil, nil, ErrTransport
	}
	// Protected DACL: только текущий SID, без наследования Everyone/Users.
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;;GA;;;" + sid + ")")
	if err != nil {
		return nil, nil, ErrTransport
	}
	return name, sd, nil
}

// Start выбирает единственного владельца Windows profile до открытия registry.
// ctx ограничивает bootstrap; request передаётся существующему владельцу с ACK.
// profile — абсолютный путь профиля для namespace; его каталог здесь не открывается.
// request содержит проверяемые абсолютные пути и флаги одного CLI запуска.
// Новый Server обязан получить Close; forwarded=true означает отсутствие нового UI.
// У нового Server первоначальный request обрабатывает caller; Requests передаёт
// только последующие запуски. nil ctx/неверные данные дают ErrRequest, отмена —
// ошибку ctx, системный отказ или отсутствие ACK — ErrTransport.
// Ошибка не разрешает fallback ко второму экземпляру с тем же профилем.
func Start(ctx context.Context, profile string, request Request) (*Server, bool, error) {
	if ctx == nil {
		return nil, false, ErrRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	data, err := encode(request)
	if err != nil {
		return nil, false, err
	}
	name, sd, err := pipeName(profile)
	if err != nil {
		return nil, false, err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	h, err := windows.CreateNamedPipe(name,
		windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		1, 4096, 4096, 0, &sa)
	runtime.KeepAlive(sd)
	if err == nil {
		serverCtx, stop := context.WithCancel(context.Background())
		s := &Server{requests: make(chan Request), stop: stop, done: make(chan struct{})}
		go func() {
			defer close(s.done)
			defer close(s.requests)
			defer windows.CloseHandle(h)
			defer func() {
				if recover() != nil {
					slog.Error("сбой Windows launch transport", "stack", string(debug.Stack()))
					s.failure = ErrTransport
				}
			}()
			s.failure = s.serve(serverCtx, h)
		}()
		return s, false, nil
	}
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_PIPE_BUSY) {
		return nil, false, ErrTransport
	}
	ctx, cancel := context.WithTimeout(ctx, exchangeTimeout)
	defer cancel()
	if err = forward(ctx, name, data); err != nil {
		return nil, false, ErrTransport
	}
	return nil, true, nil
}

// pending выполняет один overlapped syscall; после отмены ждёт завершения I/O
// до освобождения OVERLAPPED/event/буфера. CloseHandle не заменяет это ожидание.
func pending(ctx context.Context, h windows.Handle, operation func(*windows.Overlapped) error) (uint32, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(event)
	o := windows.Overlapped{HEvent: event}
	err = operation(&o)
	if errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		return 0, nil
	}
	if err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	var done uint32
	if err == nil {
		err = windows.GetOverlappedResult(h, &o, &done, false)
		return done, err
	}
	for {
		if err = ctx.Err(); err != nil {
			windows.CancelIoEx(h, &o)
			// ERROR_NOT_FOUND у Cancel означает уже завершённый syscall;
			// GetOverlappedResult всё равно завершает владение структурой.
			windows.GetOverlappedResult(h, &o, &done, true)
			return done, err
		}
		status, waitErr := windows.WaitForSingleObject(event, 50)
		if waitErr != nil {
			windows.CancelIoEx(h, &o)
			windows.GetOverlappedResult(h, &o, &done, true)
			return done, waitErr
		}
		if status == windows.WAIT_OBJECT_0 {
			err = windows.GetOverlappedResult(h, &o, &done, false)
			return done, err
		}
	}
}

// transfer читает/пишет ровно b; нулевой прогресс и оборванный frame — ошибка.
func transfer(ctx context.Context, h windows.Handle, b []byte, write bool) error {
	for len(b) != 0 {
		// x/sys обращается к done даже для OVERLAPPED в race-сборке.
		// Итоговый размер берётся только из GetOverlappedResult в pending.
		var immediate uint32
		n, err := pending(ctx, h, func(o *windows.Overlapped) error {
			if write {
				return windows.WriteFile(h, b, &immediate, o)
			}
			return windows.ReadFile(h, b, &immediate, o)
		})
		if err != nil {
			return err
		}
		if n == 0 || uint64(n) > uint64(len(b)) {
			return io.ErrUnexpectedEOF
		}
		b = b[n:]
	}
	return nil
}

// serve последовательно обслуживает по одному клиенту; malformed/зависший
// клиент не закрывает listener и не создаёт дополнительных goroutine.
func (s *Server) serve(ctx context.Context, h windows.Handle) error {
	for ctx.Err() == nil {
		_, err := pending(ctx, h, func(o *windows.Overlapped) error { return windows.ConnectNamedPipe(h, o) })
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return ErrTransport
		}
		clientCtx, cancel := context.WithTimeout(ctx, exchangeTimeout)
		s.receive(clientCtx, h)
		cancel()
		windows.DisconnectNamedPipe(h)
	}
	return nil
}

// receive подтверждает только доставленный Go-получателю schema-1 frame.
// Последний receipt запрещает Disconnect до чтения ACK клиентом.
func (s *Server) receive(ctx context.Context, h windows.Handle) {
	header := make([]byte, 8)
	if transfer(ctx, h, header, false) != nil || string(header[:4]) != "UEL1" {
		return
	}
	n := binary.LittleEndian.Uint32(header[4:])
	if n == 0 || n > maxRequestBytes {
		return
	}
	b := make([]byte, n)
	if transfer(ctx, h, b, false) != nil {
		return
	}
	r, err := decode(b)
	if err != nil {
		return
	}
	select {
	case s.requests <- r:
	case <-ctx.Done():
		return
	}
	if transfer(ctx, h, []byte{1}, true) != nil {
		return
	}
	transfer(ctx, h, make([]byte, 1), false)
}

// forward ждёт только чужой endpoint, не создавая registry или файлов профиля.
// Не повторяет frame после отправки: неизвестный ACK не должен дублировать запрос.
func forward(ctx context.Context, name *uint16, b []byte) error {
	var h windows.Handle
	for {
		var err error
		h, err = windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.READ_CONTROL, 0, nil,
			windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	defer windows.CloseHandle(h)
	// Не передаём пути endpoint с владельцем другого пользователя.
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	user, userErr := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || userErr != nil || owner == nil || !owner.Equals(user.User.Sid) {
		return ErrTransport
	}
	// Explorer предоставляет foreground-право вторичному процессу. Передаём его
	// владельцу pipe до запроса активации; отказ ОС не мешает открыть файл.
	var pid uint32
	if windows.GetNamedPipeServerProcessId(h, &pid) == nil {
		allowForeground.Call(uintptr(pid))
	}
	header := make([]byte, 8)
	copy(header, "UEL1")
	binary.LittleEndian.PutUint32(header[4:], uint32(len(b)))
	if err := transfer(ctx, h, header, true); err != nil {
		return err
	}
	if err := transfer(ctx, h, b, true); err != nil {
		return err
	}
	ack := []byte{0}
	if err := transfer(ctx, h, ack, false); err != nil {
		return err
	}
	if ack[0] != 1 {
		return ErrTransport
	}
	// ACK уже подтверждён; потеря последнего receipt не отменяет принятый запрос.
	transfer(ctx, h, []byte{1}, true)
	return nil
}

// allowForeground передаёт разрешение Windows поднять уже работающее окно.
var allowForeground = windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow")
