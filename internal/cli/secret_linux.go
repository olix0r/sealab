//go:build linux

package cli

import (
	"context"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/secrets"
)

// readHidden reads one line from the terminal fd with its echo off, until ctx
// ends, and then puts the state of the terminal back. term.ReadPassword does not
// end with a context: an interrupt leaves it at its read.
func readHidden(ctx context.Context, fd int) ([]byte, error) {
	was, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return nil, err
	}
	quiet := *was
	quiet.Lflag &^= unix.ECHO
	quiet.Lflag |= unix.ICANON | unix.ISIG
	quiet.Iflag |= unix.ICRNL
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &quiet); err != nil {
		return nil, err
	}
	defer unix.IoctlSetTermios(fd, unix.TCSETS, was)
	// The end of ctx writes to the pipe, which ends the wait for the terminal.
	ended, end, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer ended.Close()
	defer end.Close()
	defer context.AfterFunc(ctx, func() { end.Write([]byte{0}) })()
	var line []byte
	buf := make([]byte, 4096)
	for len(line) <= secrets.MaxValue {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}, {Fd: int32(ended.Fd()), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, -1); errors.Is(err, unix.EINTR) {
			continue
		} else if err != nil {
			return nil, err
		}
		if fds[1].Revents != 0 {
			return nil, ctx.Err()
		}
		// In canonical mode a read gives at most one line.
		n, err := unix.Read(fd, buf)
		switch {
		case errors.Is(err, unix.EINTR):
		case err != nil:
			return nil, err
		case n == 0 && len(line) == 0:
			return nil, io.EOF
		case n == 0:
			return line, nil
		case buf[n-1] == '\n':
			return append(line, buf[:n-1]...), nil
		default:
			line = append(line, buf[:n]...)
		}
	}
	return line, nil
}
