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
	Start() (io.ReadCloser, io.WriteCloser, error)
	Kill() error
	Wait() error
	PID() int
}
type ProcessFactory func() (ChildProcess, error)

type boundedStderr struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

func (b *boundedStderr) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	room := b.limit - len(b.data)
	if room > 0 {
		b.data = append(b.data, data[:min(room, len(data))]...)
	}
	return len(data), nil
}
func (b *boundedStderr) Bytes() []byte { b.mu.Lock(); defer b.mu.Unlock(); return bytes.Clone(b.data) }

type execProcess struct {
	mu      sync.Mutex
	command *exec.Cmd
	process *os.Process
	stderr  boundedStderr
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	started bool
}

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
func (p *execProcess) Kill() error {
	p.mu.Lock()
	process := p.process
	p.mu.Unlock()
	if process == nil {
		return ErrBusy
	}
	return process.Kill()
}
func (p *execProcess) Wait() error { return p.command.Wait() }
func (p *execProcess) PID() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.process == nil {
		return 0
	}
	return p.process.Pid
}
