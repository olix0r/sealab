package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"golang.org/x/sys/unix"
)

// MaxEntries bounds the entries of the directory of the host's services that
// one listing reads. A host has a few services, and each listing of the
// host's socket asks each service for its description, so the bound keeps one
// listing to a known cost. An entry that is no service counts too.
const MaxEntries = 64

// ErrTooMany is the error of a listing of a directory that holds more than
// MaxEntries entries. Such a listing holds no service, because which entries a
// partial read gives depends on the file system, and a listing must not change
// from one read to the next with no change of the directory. Names wraps it in
// an error that names the directory and says what the operator does.
var ErrTooMany = fmt.Errorf("the directory of the host's services holds more than %d entries", MaxEntries)

// Dir is the directory of the host's services. It keeps nothing of what the
// directory holds: each call of Names, Has and Dial reads the directory as it
// is then, so a service that appears, goes or returns is seen at the next
// call, and no state of Dir's can be stale.
//
// A service is a directory whose name is a ValidName, which holds the socket
// SocketName or nothing at that path. A directory with no socket is a service
// that is down. A link, a regular file, a FIFO or a directory at the socket's
// path is no service, and neither is a link or a file in place of the
// directory. No call follows a link below the directory.
type Dir struct {
	path string
}

// DirAt returns the directory of the host's services at path, an absolute,
// clean path. It reads nothing and changes nothing, so the directory may be
// absent, and each call then finds no service. It is for a program that calls
// a service and does not own the directory: the Linker uses OpenDir.
func DirAt(path string) (*Dir, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("the directory of the host's services %q is not an absolute, clean path", path)
	}
	return &Dir{path: path}, nil
}

// OpenDir returns the directory of the host's services at path, as DirAt does,
// and path must be a directory that is not a link. It sets the mode of the
// directory to 0700: a socket of a service takes any scope that a caller
// states, so the mode alone keeps another user of the host from every service.
func OpenDir(path string) (*Dir, error) {
	d, err := DirAt(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("the directory of the host's services: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("the directory of the host's services %s is not a directory, or is a link", path)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return nil, fmt.Errorf("the directory of the host's services: %w", err)
	}
	return d, nil
}

// Path returns the path of the directory.
func (d *Dir) Path() string { return d.path }

// Names returns the name of each service in the directory now, sorted. It
// reads at most MaxEntries entries, and returns no name and an error that
// wraps ErrTooMany when the directory holds more.
func (d *Dir) Names() ([]string, error) {
	f, err := os.OpenFile(d.path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("the directory of the host's services: %w", err)
	}
	defer f.Close()
	entries, err := f.ReadDir(MaxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("the directory of the host's services: %w", err)
	}
	if len(entries) > MaxEntries {
		return nil, fmt.Errorf("%w, so a listing holds none of them: remove from %s each entry that is not a service. Until then a call by name still reaches its service", ErrTooMany, d.path)
	}
	root := int(f.Fd())
	var names []string
	for _, e := range entries {
		st, fd := probe(root, e.Name())
		if fd >= 0 {
			unix.Close(fd)
		}
		if st != absent {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

// Has reports whether the directory holds the service called name now, up or
// down.
func (d *Dir) Has(name string) bool {
	root, err := d.open()
	if err != nil {
		return false
	}
	defer unix.Close(root)
	st, fd := probe(root, name)
	if fd >= 0 {
		unix.Close(fd)
	}
	return st != absent
}

// Dial connects to the socket of the service called name.
//
// It opens the directory, the service's directory and the socket each
// without following a link, checks that the last is a socket, and connects
// through /proc/self/fd to the socket that it opened. A connect by the path
// would follow a link that a service's program puts at its own socket's path
// between the check and the connect: the program owns that directory, and the
// Linker can reach sockets that no service may, such as the Runner's.
func (d *Dir) Dial(ctx context.Context, name string) (net.Conn, error) {
	root, err := d.open()
	if err != nil {
		return nil, err
	}
	defer unix.Close(root)
	st, fd := probe(root, name)
	switch st {
	case absent:
		return nil, errors.New("the host has no service of this name")
	case down:
		return nil, errors.New("the service has no socket")
	}
	defer unix.Close(fd)
	if afterProbe != nil {
		afterProbe(name)
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", fmt.Sprintf("/proc/self/fd/%d", fd))
}

// afterProbe, when set, runs in Dial between the probe and the connect. A
// test sets it to swap what is at a socket's path at that point.
var afterProbe func(name string)

func (d *Dir) open() (int, error) {
	return unix.Open(d.path, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

// state is what the directory holds under one name.
type state int

const (
	absent state = iota // no service
	down                // a service with no socket
	up                  // a service with its socket
)

// probe reads what root, the directory of the services, holds under name.
// For a service that is up it also returns a descriptor of its socket, opened
// with O_PATH, which the caller closes; otherwise the descriptor is -1.
func probe(root int, name string) (state, int) {
	if !ValidName(name) {
		return absent, -1
	}
	// O_DIRECTORY with O_NOFOLLOW refuses a link and a file alike.
	dir, err := unix.Openat(root, name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return absent, -1
	}
	defer unix.Close(dir)
	// With O_PATH and O_NOFOLLOW, a link at the path opens as the link
	// itself, so the check below sees it and refuses it. O_PATH also opens a
	// FIFO without waiting for a writer.
	sock, err := unix.Openat(dir, SocketName, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return down, -1
	}
	if err != nil {
		return absent, -1
	}
	var st unix.Stat_t
	if unix.Fstat(sock, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		unix.Close(sock)
		return absent, -1
	}
	return up, sock
}
