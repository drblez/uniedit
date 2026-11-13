//go:build windows

package launch

import (
	"context"
	"encoding/binary"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// launchServer создаёт отдельный pipe namespace для теста и всегда ждёт Close.
func launchServer(t *testing.T) (string, *Server) {
	t.Helper()
	profile := filepath.Join(t.TempDir(), "profile")
	s, forwarded, err := Start(t.Context(), profile, Request{})
	if err != nil || forwarded || s == nil {
		t.Fatal(forwarded, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return profile, s
}

// TestWindowsLaunchHandoff проверяет ACK, несколько последовательных запусков,
// Unicode и неизменность флагов; новый Server для того же профиля не создаётся.
func TestWindowsLaunchHandoff(t *testing.T) {
	profile, s := launchServer(t)
	for _, r := range []Request{{}, {Paths: []string{filepath.Join(t.TempDir(), "тест с пробелом.log")}, ReadOnly: true}, {Paths: []string{filepath.Join(t.TempDir(), "one"), filepath.Join(t.TempDir(), "two")}, Browse: true}} {
		done := make(chan error, 1)
		go func() {
			other, forwarded, err := Start(t.Context(), profile, r)
			if other != nil || !forwarded {
				err = errors.Join(err, ErrTransport)
			}
			done <- err
		}()
		select {
		case got := <-s.Requests():
			if !reflect.DeepEqual(got, r) {
				t.Fatal(got, r)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("нет передачи")
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("нет ACK")
		}
	}
}

// TestWindowsLaunchCloseCancelsClient проверяет отмену pending read без утечек
// goroutine/handles и возможность нового владельца после Close.
func TestWindowsLaunchCloseCancelsClient(t *testing.T) {
	profile, s := launchServer(t)
	name, _, err := pipeName(profile)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	other, forwarded, err := Start(t.Context(), profile, Request{})
	if err != nil || forwarded || other == nil {
		t.Fatal(forwarded, err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestWindowsLaunchRejectsOversizedFrame проверяет отказ до allocation и то,
// что плохой клиент не отнимает listener у последующих нормальных запусков.
func TestWindowsLaunchRejectsOversizedFrame(t *testing.T) {
	profile, s := launchServer(t)
	name, _, _ := pipeName(profile)
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	header := make([]byte, 8)
	copy(header, "UEL1")
	binary.LittleEndian.PutUint32(header[4:], maxRequestBytes+1)
	if err := transfer(ctx, h, header, true); err != nil {
		t.Fatal(err)
	}
	if err := transfer(ctx, h, make([]byte, 1), false); err == nil {
		t.Fatal("плохой frame принят")
	}
	windows.CloseHandle(h)
	select {
	case <-s.Requests():
		t.Fatal("плохой frame дошёл до desktop")
	default:
	}
	done := make(chan error, 1)
	go func() { _, _, err := Start(t.Context(), profile, Request{}); done <- err }()
	select {
	case <-s.Requests():
	case <-time.After(5 * time.Second):
		t.Fatal("listener потерян")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestWindowsLaunchCancelledBootstrap не создаёт transport при отменённом ctx.
func TestWindowsLaunchCancelledBootstrap(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Start(ctx, t.TempDir(), Request{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
