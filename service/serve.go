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
// begins to stop, and nil for a context that no server of ServeUnix, ServeAt or
// ServeNamed made. A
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

// headTimeout bounds the time to read the head of a request, as the Linker
// bounds it on a realm socket.
const headTimeout = 10 * time.Second

// idleTimeout bounds the time for which a connection has no call. It is long
// enough that a client that polls keeps its connection, and a client whose
// connection ended asks again.
const idleTimeout = 2 * time.Minute

// writeByteTimeout bounds the time for which a connection of HTTP/2 takes no
// byte of a write. A deadline of a stream does not end such a write: the reset
// of the stream waits behind it, and the handler waits for the reset.
const writeByteTimeout = 30 * time.Second

// NewServer returns a server of h with the defaults of a service: a bound on
// the head of a request and on an idle connection, and no answer of net/http's own to "OPTIONS *", which
// Go gives before h sees it, so that h's rules hold for it too. A body and an
// answer have no bound of time, because a stream can last long. But a
// connection of HTTP/2 whose client takes no byte of a write for
// writeByteTimeout ends, with each of its calls. A program with another need
// sets the member.
func NewServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: headTimeout, IdleTimeout: idleTimeout, DisableGeneralOptionsHandler: true, HTTP2: &http.HTTP2Config{WriteByteTimeout: writeByteTimeout}}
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
	ln, err := listenUnix("unix", path, 0o600)
	if err != nil {
		return err
	}
	return serveOn(ctx, ln, true, srv, wrap)
}

// ServeDir is the directory in a task where a server binds one socket
// NAME.sock for each name that it serves.
const ServeDir = "/run/sealab/serve"

// ServeNamed serves srv on the socket NAME.sock in ServeDir, as ServeAt serves
// name on a path, with the same stop and the same Stopping, but with no READY=1,
// because a task is no unit of type notify and a maker's environment may hold
// NOTIFY_SOCKET, and with mode 0666:
// host.DialBelow, which dials the socket of a task that it does not trust,
// takes only a socket of that mode. ValidServedName must take name. A program that
// serves several names calls ServeNamed once for each, with one http.Server
// each.
func ServeNamed(ctx context.Context, name string, srv *http.Server) error {
	return serveNamed(ctx, ServeDir, name, srv)
}

// ListenNamed returns a listener on the socket NAME.sock with the mode 0666 in
// the directory dir, in place of a stale socket. The socket is ready when it
// returns, for a program that must say so before it goes on. The caller serves
// it and closes it. The socket is a plain stream socket and takes no delivery:
// for a served name, see ListenServed.
func ListenNamed(dir, name string) (net.Listener, error) {
	path, err := namedSocket(dir, name)
	if err != nil {
		return nil, err
	}
	return listenUnix("unix", path, 0o666)
}

// ListenServed is ListenNamed for the server srv of name, with the listener of
// ServeNamed: it takes deliveries of connect/v1, and ListenServed sets srv to
// serve them. The caller serves srv on the listener, and calls end after it
// closed srv.
func ListenServed(dir, name string, srv *http.Server) (ln net.Listener, end func(), err error) {
	path, err := namedSocket(dir, name)
	if err != nil {
		return nil, nil, err
	}
	return listenServed(path, name, 0o666, srv)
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

// ServeAt serves srv as the server of name: on socket, with the mode 0600 and
// the READY=1 of ServeUnix, or with ServeNamed under name when socket is empty.
// The socket takes deliveries of connect/v1, and srv serves their
// connections.
func ServeAt(ctx context.Context, socket, name string, srv *http.Server) error {
	if socket == "" {
		return ServeNamed(ctx, name, srv)
	}
	return serveName(ctx, socket, name, 0o600, true, srv)
}

// serveNamed is ServeNamed in the directory dir.
func serveNamed(ctx context.Context, dir, name string, srv *http.Server) error {
	path, err := namedSocket(dir, name)
	if err != nil {
		return err
	}
	return serveName(ctx, path, name, 0o666, false, srv)
}

// serveName serves srv as the server of name at path.
func serveName(ctx context.Context, path, name string, mode os.FileMode, ready bool, srv *http.Server) error {
	ln, end, err := listenServed(path, name, mode, srv)
	if err != nil {
		return err
	}
	// After the stop of srv, so that the last calls send their spans.
	defer end()
	return serveOn(ctx, ln, ready, srv, nil)
}

// serveOn serves srv on ln as ServeUnixWith does, with ready to say whether it
// sends READY=1.
func serveOn(ctx context.Context, ln net.Listener, ready bool, srv *http.Server, wrap func(net.Listener) net.Listener) error {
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

// listenUnix listens on a unix socket of the network network at path with the
// mode mode. A stale socket
// file at path is replaced. Any other file at path is an error, and listenUnix
// leaves it alone.
func listenUnix(network, path string, mode os.FileMode) (net.Listener, error) {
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
	ln, err := net.Listen(network, path)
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
