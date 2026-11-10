package worker

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/platform"
)

// ChildProcess оставляет Start/Wait одному владельцу. Kill может вызываться
// независимо; неуспешный/зависший Wait не объявляется завершением процесса.
type ChildProcess interface {
	// Start однократно запускает child и возвращает owned stdout reader/stdin
	// writer либо ошибку. Успех требует единственного Wait физического owner.
	Start() (io.ReadCloser, io.WriteCloser, error)
	// Kill запрашивает физическую остановку и возвращает системную ошибку;
	// nil не заменяет Wait и не освобождает resource/role slot.
	Kill() error
	// Wait ждёт физический exit, возвращает статус/ошибку. До возврата
	// процесс не считается завершённым, даже после успешного Kill.
	Wait() error
	// PID возвращает числовой process ID либо ноль до успешного Start.
	PID() int
}

// ProcessFactory без параметров создаёт новую незапущенную ChildProcess
// capability либо ошибку; nil,nil недопустим. Supervisor получает lifecycle
// Start/Wait и удерживает глобальный слот при неподтверждённом исходе.
type ProcessFactory func() (ChildProcess, error)

// boundedStderr под mu хранит data префикс stderr размером не больше limit;
// хвост не накапливается и не блокирует child. Внешний текст не является SafeFault.
type boundedStderr struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

// Write принимает заимствованный data и копирует лишь оставшийся префикс
// до limit; хвост осознанно отбрасывается для bounded stderr. Возвращает len(data),
// nil даже при полном буфере, чтобы child не блокировался на диагностике.
func (b *boundedStderr) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	room := b.limit - len(b.data)
	if room > 0 {
		b.data = append(b.data, data[:min(room, len(data))]...)
	}
	return len(data), nil
}

// Bytes возвращает независимую копию сохранённого bounded stderr под mutex.
// Байты могут содержать недоверенные сообщения и не должны логироваться без фильтрации.
func (b *boundedStderr) Bytes() []byte { b.mu.Lock(); defer b.mu.Unlock(); return bytes.Clone(b.data) }

// execProcess связывает command с physical process и bounded stderr.
// mu защищает process/stdin/stdout/started; pipes публикуются после Start,
// единственный Wait принадлежит Supervisor, Kill может прийти независимо.
type execProcess struct {
	mu      sync.Mutex
	command *exec.Cmd
	process *os.Process
	stderr  boundedStderr
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	started bool
}

// minimalEnvironment передаёт worker только системные temp/locale/timezone
// переменные allowlist, исключая пользовательские пути расширений и секреты окружения.
func minimalEnvironment() []string {
	allowed := []string{"SystemRoot", "WINDIR", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE", "TZ"}
	var environment []string
	for _, item := range os.Environ() {
		key, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		for _, name := range allowed {
			if strings.EqualFold(key, name) {
				environment = append(environment, item)
				break
			}
		}
	}
	return environment
}

// ExecFactory принимает абсолютный executable без NUL и поддержанную role.
// Возвращает фабрику ChildProcess либо ErrProtocol. Фабрика создаёт команду
// ровно executable --role role без shell, с минимальным окружением и
// платформенной изоляцией; процесс запускает лишь Start, stderr ограничен 64 КиБ.
func ExecFactory(executable string, role Role) (ProcessFactory, error) {
	if !filepath.IsAbs(executable) || strings.ContainsRune(executable, 0) || !validRole(role) {
		return nil, ErrProtocol
	}
	return func() (ChildProcess, error) {
		command := exec.Command(executable, "--role", string(role))
		command.Env = minimalEnvironment()
		platform.ConfigureWorkerCommand(command)
		process := &execProcess{command: command, stderr: boundedStderr{limit: 64 << 10}}
		command.Stderr = &process.stderr
		return process, nil
	}, nil
}

// Start однократно создаёт pipe stdin/stdout и запускает собственный executable.
// Возвращает owned stdout reader, stdin writer и ошибку; при отказе создания/
// запуска закрывает уже созданные pipes. Успешный процесс требует физического Wait,
// которым владеет Supervisor; повтор Start не является допустимым retry.
func (p *execProcess) Start() (io.ReadCloser, io.WriteCloser, error) {
	stdin, err := p.command.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := p.command.StdoutPipe()
	if err != nil {
		return nil, nil, errors.Join(err, stdin.Close())
	}
	if err = p.command.Start(); err != nil {
		return nil, nil, errors.Join(err, stdin.Close(), stdout.Close())
	}
	p.mu.Lock()
	p.process = p.command.Process
	p.stdin = stdin
	p.stdout = stdout
	p.started = true
	p.mu.Unlock()
	return stdout, stdin, nil
}

// Kill посылает сигнал физическому process либо возвращает ErrBusy до Start.
// Ошибка/успех системного Kill не доказывает завершения: необходим отдельный Wait.
func (p *execProcess) Kill() error {
	p.mu.Lock()
	process := p.process
	p.mu.Unlock()
	if process == nil {
		return ErrBusy
	}
	return process.Kill()
}

// Wait возвращает фактический исход единственного ожидания exec.Cmd.
// Вызывается одним владельцем после Start; ненулевая ошибка может означать exit
// со статусом отказа, но зависший/невернувшийся Wait не считается завершённым.
func (p *execProcess) Wait() error { return p.command.Wait() }

// PID возвращает числовой process ID после Start либо ноль до него.
// Ненулевой PID не доказывает, что процесс ещё жив или что Wait уже подтверждён.
func (p *execProcess) PID() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.process == nil {
		return 0
	}
	return p.process.Pid
}
