package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

// shutdownGrace bounds the wait for requests in progress at shutdown.
const shutdownGrace = 10 * time.Second

// ServeUnix serves srv on a unix socket at path until ctx ends, then shuts
// srv down. A stale socket file at path is replaced. Any other file at path is
// an error, and ServeUnix leaves it alone. The socket has mode 0600.
func ServeUnix(ctx context.Context, path string, srv *http.Server) error {
	return ServeUnixWith(ctx, path, srv, nil)
}

// ServeUnixWith is ServeUnix, and it serves srv on wrap's listener when wrap
// is not nil.
func ServeUnixWith(ctx context.Context, path string, srv *http.Server, wrap func(net.Listener) net.Listener) error {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != os.ModeSocket {
			return fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return err
	}
	served := ln
	if wrap != nil {
		served = wrap(ln)
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(served) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		srv.Close()
		return err
	}
	return nil
}
