package service

import (
	"errors"
	"net"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A socket is served until a connect says that nobody listens. A program with a
// full queue answers EAGAIN, and a program with a socket of another type answers
// EPROTOTYPE: both are there.
func TestASocketThatAProgramServesAndThatTakesNoConnectIsNotStale(t *testing.T) {
	listen := func(t *testing.T, typ int) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "x.sock")
		fd, err := syscall.Socket(syscall.AF_UNIX, typ|syscall.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { syscall.Close(fd) })
		if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Listen(fd, 0); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, served := range map[string]func(t *testing.T) string{
		"a full queue": func(t *testing.T) string {
			path := listen(t, syscall.SOCK_STREAM)
			for range 8 {
				c, err := net.Dial("unix", path)
				if errors.Is(err, syscall.EAGAIN) {
					return path
				}
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { c.Close() })
			}
			t.Fatal("the queue does not fill")
			return ""
		},
		"a socket of another type": func(t *testing.T) string { return listen(t, syscall.SOCK_SEQPACKET) },
	} {
		t.Run(name, func(t *testing.T) {
			path := served(t)
			if err := Unserved(path); err == nil || !strings.Contains(err.Error(), "another program serves the socket "+path) {
				t.Errorf("Unserved gives %v, want that another program serves the socket", err)
			}
		})
	}
}
