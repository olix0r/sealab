package label

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/service"
)

// A service of the host serves on the socket socketName in a directory of its
// name, and those directories are in one directory
// (docs/reference/services.md, "The host's services"). The label service finds
// its key service there when it is a service of the host.
const socketName = "service.sock"

// validHostName reports whether name can be the name of a service of the host.
// A name that starts with "sealab", in any case, is the system's, but for the
// two names of the telemetry service.
func validHostName(name string) bool {
	return len(name) <= 48 && service.ValidServiceName(name) &&
		(name == "sealab.telemetry.write" || name == "sealab.telemetry.read" || !strings.HasPrefix(strings.ToLower(name), "sealab"))
}

// socketPath returns the path of the socket of the service called name, below
// dir, the directory of the host's services.
func socketPath(dir, name string) string { return filepath.Join(dir, name, socketName) }

// afterCheck, when set, runs in dialService between the check of the socket
// and the connect.
var afterCheck func()

// dialService connects to the socket of the service called name below dir.
//
// It opens dir, the service's directory and the socket each without following
// a link, checks that the last is a socket, and connects through
// /proc/self/fd to the socket that it opened. A connect by the path would
// follow a link that the service's program puts at its socket's path: the
// program owns that directory.
func dialService(ctx context.Context, dir, name string) (net.Conn, error) {
	const flags = unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC
	absent := errors.New("the host has no service of this name")
	root, err := unix.Open(dir, flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(root)
	own, err := unix.Openat(root, name, flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, absent
	}
	defer unix.Close(own)
	// With O_PATH and O_NOFOLLOW, a link opens as the link itself, so the
	// check of the type refuses it.
	sock, err := unix.Openat(own, socketName, flags, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, errors.New("the service has no socket")
	}
	if err != nil {
		return nil, absent
	}
	defer unix.Close(sock)
	var st unix.Stat_t
	if unix.Fstat(sock, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, absent
	}
	if afterCheck != nil {
		afterCheck()
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", fmt.Sprintf("/proc/self/fd/%d", sock))
}
