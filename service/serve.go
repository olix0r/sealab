package service

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// shutdownGrace bounds the wait for requests in progress at shutdown. It is
// shorter than the 10 seconds after which podman kills a container that has not
// ended on SIGTERM, so that a program that waits it out still ends by itself.
const shutdownGrace = 8 * time.Second

// stoppingKey is the key of the channel of Stopping in a request's context.
type stoppingKey struct{}

// Stopping returns a channel that closes when the server of ctx's request
// begins to stop, and nil for a context that no server of ServeUnix made. A
// call that has no end of its own, such as a stream, ends when it closes, so
// that the stop need not wait out its grace. A call that ends by itself may
// go on: it has the grace to finish.
//
// The stop must not cancel the request's context instead: that would end
// every call in progress, and leave none its grace.
func Stopping(ctx context.Context) <-chan struct{} {
	c, _ := ctx.Value(stoppingKey{}).(chan struct{})
	if c == nil {
		return nil
	}
	return c
}

// ServeUnix serves srv on a unix socket at path until ctx ends, then shuts
// srv down. A stale socket file at path is replaced. Any other file at path is
// an error, and ServeUnix leaves it alone. The socket has mode 0600.
func ServeUnix(ctx context.Context, path string, srv *http.Server) error {
	return ServeUnixWith(ctx, path, srv, nil)
}

// ServeUnixWith is ServeUnix, and it serves srv on wrap's listener when wrap
// is not nil. When the environment holds a nonempty NOTIFY_SOCKET, it sends
// READY=1 to that socket once the listener has its mode, so that a unit of
// type notify counts as started when the socket takes a connection. A program
// with two sockets says ready at its first. If the send fails, it closes the
// listener and returns the error. At the stop, it closes the channel of
// Stopping of each request, and then waits for the calls in progress for at
// most shutdownGrace. It sets srv.BaseContext.
func ServeUnixWith(ctx context.Context, path string, srv *http.Server, wrap func(net.Listener) net.Listener) error {
	return serveUnix(ctx, path, 0o600, true, srv, wrap)
}

// ServeDir is the directory in a task where a server binds one socket
// NAME.sock for each name that it serves.
const ServeDir = "/run/sealab/serve"

// ServeNamed serves srv on the socket NAME.sock in ServeDir, as ServeUnixWith
// serves a path, with the same stop and the same Stopping, but with no READY=1,
// because a task is no unit of type notify and a maker's environment may hold
// NOTIFY_SOCKET, and with mode 0666:
// host.DialBelow, which dials the socket of a task that it does not trust,
// takes only a socket of that mode. ValidServedName must take name. A program that
// serves several names calls ServeNamed once for each, with one http.Server
// each.
func ServeNamed(ctx context.Context, name string, srv *http.Server) error {
	return serveNamed(ctx, ServeDir, name, srv)
}

// ServeNamedWith is ServeNamed, and it serves srv on wrap's listener.
func ServeNamedWith(ctx context.Context, name string, srv *http.Server, wrap func(net.Listener) net.Listener) error {
	path, err := namedSocket(ServeDir, name)
	if err != nil {
		return err
	}
	return serveUnix(ctx, path, 0o666, false, srv, wrap)
}

// ListenNamed returns the listener of ServeNamed for name in the directory dir,
// which is ServeDir in a task: the socket NAME.sock with the mode 0666, in place
// of a stale socket. The socket is ready when it returns, for a program that
// must say so before it goes on. The caller serves it and closes it.
func ListenNamed(dir, name string) (net.Listener, error) {
	path, err := namedSocket(dir, name)
	if err != nil {
		return nil, err
	}
	return listenUnix(path, 0o666)
}

// namedSocket is the path of the socket of name in dir.
func namedSocket(dir, name string) (string, error) {
	if !ValidServedName(name) {
		return "", fmt.Errorf("%q is not a service name: %s", name, ServedNameForm)
	}
	return filepath.Join(dir, name+".sock"), nil
}

// RealmSocket is the socket of a task's realm, in the task.
const RealmSocket = "/run/sealab/sealab.sock"

// CheckSocketFlag checks the flag --socket of a service's program after the
// parse of fs. With the flag, the program is a service of the host, and the
// path must be absolute: an empty one is a fault of a unit, and not a task that
// serves. Without it, the program serves name as a task that serves the name,
// its own or its daemon's. ServeAt then takes the flag's value.
func CheckSocketFlag(fs *flag.FlagSet, name, socket string) error {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "socket" })
	if given {
		if !filepath.IsAbs(socket) {
			return errors.New("--socket needs an absolute path")
		}
		return nil
	}
	if !ValidServedName(name) {
		return fmt.Errorf("--name is %q, which is not a service name: %s", name, ServedNameForm)
	}
	if _, err := os.Stat(ServeDir); err != nil {
		return fmt.Errorf("without --socket it serves as a task that serves a name: %w", err)
	}
	return nil
}

// ServeAt serves srv with ServeUnix on socket, or with ServeNamed under name
// when socket is empty.
func ServeAt(ctx context.Context, socket, name string, srv *http.Server) error {
	if socket == "" {
		return ServeNamed(ctx, name, srv)
	}
	return ServeUnix(ctx, socket, srv)
}

// serveNamed is ServeNamed in the directory dir.
func serveNamed(ctx context.Context, dir, name string, srv *http.Server) error {
	path, err := namedSocket(dir, name)
	if err != nil {
		return err
	}
	return serveUnix(ctx, path, 0o666, false, srv, nil)
}

// serveUnix is ServeUnixWith with the mode of the socket as a parameter, and
// with ready to say whether it sends READY=1.
func serveUnix(ctx context.Context, path string, mode os.FileMode, ready bool, srv *http.Server, wrap func(net.Listener) net.Listener) error {
	ln, err := listenUnix(path, mode)
	if err != nil {
		return err
	}
	if ready {
		if err := notifyReady(); err != nil {
			ln.Close()
			return err
		}
	}
	served := ln
	if wrap != nil {
		served = wrap(ln)
	}
	stopping := make(chan struct{})
	base := srv.BaseContext
	srv.BaseContext = func(l net.Listener) context.Context {
		ctx := context.Background()
		if base != nil {
			ctx = base(l)
		}
		return context.WithValue(ctx, stoppingKey{}, stopping)
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(served) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	close(stopping)
	shutdown, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		srv.Close()
		return err
	}
	return nil
}

// listenUnix listens on a unix socket at path with the mode mode. A stale socket
// file at path is replaced. Any other file at path is an error, and listenUnix
// leaves it alone.
func listenUnix(path string, mode os.FileMode) (net.Listener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, mode); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// notifyReady sends READY=1 to the socket that NOTIFY_SOCKET names, if any. A
// path that starts with @ names an abstract socket.
func notifyReady() error {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return nil
	}
	if path[0] == '@' {
		path = "\x00" + path[1:]
	}
	c, err := net.Dial("unixgram", path)
	if err == nil {
		_, err = c.Write([]byte("READY=1"))
		c.Close()
	}
	if err != nil {
		return fmt.Errorf("NOTIFY_SOCKET %q: %w", os.Getenv("NOTIFY_SOCKET"), err)
	}
	return nil
}
