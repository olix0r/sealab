package host

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/sys/unix"
)

// DialBelow connects to the socket that the parts name below root: root, then
// each part in turn, such as realms, a daemon's id, serve and NAME.sock.
//
// A task that an operator does not trust writes the directories below root,
// so no link may lead the connect elsewhere. DialBelow opens root and each
// part with O_PATH and O_NOFOLLOW, and each part but the last with
// O_DIRECTORY too, so that a link at any of them is refused. It checks that
// the last is a socket whose permission bits are 0666 exactly, and connects
// through /proc/self/fd to the socket that it opened.
//
// The check of the mode is needed because the Linker runs as root in its
// container, and root connects to a socket whatever its mode is: a socket that
// is not world-writable is not one that a task made to be served.
//
// Each part is one name: an empty part, "." and ".." and a part that holds a
// slash are refused.
func DialBelow(ctx context.Context, root string, parts ...string) (net.Conn, error) {
	return walkBelow(ctx, "unix", root, parts)
}

// DialPacketBelow is DialBelow of a SOCK_SEQPACKET socket, on which a server
// takes the deliveries of sealab.olix0r.net/connect/v1.
func DialPacketBelow(ctx context.Context, root string, parts ...string) (net.Conn, error) {
	return walkBelow(ctx, "unixpacket", root, parts)
}

func walkBelow(ctx context.Context, network, root string, parts []string) (net.Conn, error) {
	if len(parts) == 0 {
		return nil, errors.New("no part of a path to dial")
	}
	dir, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("the root of the dial: %w", err)
	}
	for i, part := range parts {
		if part == "" || part == "." || part == ".." || strings.Contains(part, "/") {
			unix.Close(dir)
			return nil, fmt.Errorf("the part %q of the path is not a name", part)
		}
		flags := unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if i < len(parts)-1 {
			flags |= unix.O_DIRECTORY
		}
		next, err := unix.Openat(dir, part, flags, 0)
		unix.Close(dir)
		if err != nil {
			return nil, fmt.Errorf("the part %q of the path: %w", part, err)
		}
		dir = next
	}
	defer unix.Close(dir)
	var st unix.Stat_t
	if err := unix.Fstat(dir, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, errors.New("the last part of the path is not a socket")
	}
	if st.Mode&0o7777 != 0o666 {
		return nil, fmt.Errorf("the socket has mode %04o, not 0666", st.Mode&0o7777)
	}
	if afterWalk != nil {
		afterWalk()
	}
	return (&net.Dialer{}).DialContext(ctx, network, fmt.Sprintf("/proc/self/fd/%d", dir))
}

// afterWalk, when set, runs in DialBelow between the check and the connect. A
// test sets it to swap what is at the socket's path at that point.
var afterWalk func()
