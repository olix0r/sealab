// Package host holds the seam between sealab and the host's services. The
// host level is systemd's: a service of the host is a program that a unit of
// the operator's runs, and it serves on the socket
// $XDG_RUNTIME_DIR/sealab/services/<name>/service.sock. Its name is the name
// of that directory, and nothing registers it but its socket. Dir finds the
// services there, and Unit prints a Quadlet unit for one. docs/reference/services.md, "The
// host's services", gives the rules for an operator.
package host

import (
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"tangled.org/olix0r.net/sealab/service"
)

const (
	// ServicesDir is the directory of the host's services, below
	// $XDG_RUNTIME_DIR. Each service has a directory of its own in it, which
	// its unit and the Linker's unit mount, and the unit of a service that
	// calls it (UnitSpec.Calls), and no task mounts.
	ServicesDir = "sealab/services"
	// SocketName is a service's socket in its own directory.
	SocketName = "service.sock"

	// MaxNameLength bounds a service name. The socket's path is
	// $XDG_RUNTIME_DIR/sealab/services/<name>/service.sock, and a unix socket
	// binds at most maxSocketPath bytes (107 on Linux). With the longest
	// runtime directory that a uid gives, /run/user/4294967295, a name of 48
	// bytes leaves a path of 97, which is a margin for a longer prefix.
	MaxNameLength = 48
)

// maxSocketPath is the longest path that bind takes for a unix socket: the
// platform's sun_path, less the byte of the terminating NUL.
const maxSocketPath = len(syscall.RawSockaddrUnix{}.Path) - 1

// SocketPath returns the socket of the service called name, below dir, the
// directory of the host's services.
func SocketPath(dir, name string) string { return filepath.Join(dir, name, SocketName) }

// TelemetryWriteName is the name of the intake of the telemetry service. It is a
// name of the system's, so no operator's service and no realm takes it by
// chance, and a program of the host serves it: the Linker finds the service
// by this name, and sends it a span of each call when the host has it.
const TelemetryWriteName = "sealab.telemetry.write"

// TelemetryReadName is the name of the read half of the telemetry service. It
// is a name of the system's, as TelemetryWriteName is, and the Linker sends it
// nothing: a view finds the service by this name.
const TelemetryReadName = "sealab.telemetry.read"

// ValidName reports whether name can be the name of a service of the host: a
// service name of at most MaxNameLength bytes that is TelemetryWriteName,
// TelemetryReadName, or does not start with "sealab" in any case. The names
// below "sealab" are the system's: the Linker's own services and the
// Runner's two. A name that
// differs from one of them in case alone reads as the system's in a listing,
// so the test ignores case, and it takes the whole prefix, so that sealabx is
// refused too.
//
// internal/label, validHostName, holds a copy of this rule, as it cannot
// import this package.
func ValidName(name string) bool {
	return len(name) <= MaxNameLength &&
		service.ValidServiceName(name) &&
		(name == TelemetryWriteName || name == TelemetryReadName || !strings.HasPrefix(strings.ToLower(name), "sealab"))
}

var (
	// protocolRE is a reference of a protocol: an owner, which is a domain
	// name in lower case, one or more parts of a name, and a version.
	protocolRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+(/[a-z][a-z0-9-]*)+/v[0-9]+$`)
	// safePathRE is a path that a unit file carries as it is.
	safePathRE = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]*$`)
)

// ValidProtocol reports whether p is a reference of a protocol, such as
// anthropic.com/messages/v1. A service states its protocol in its own
// description, and the Linker passes it on only when it is one.
func ValidProtocol(p string) bool { return len(p) <= 128 && protocolRE.MatchString(p) }

// SafePath reports whether p is an absolute, clean path that a unit file
// carries as it is, with no character that systemd would expand or split at,
// and no colon, which would end the host's side of a Volume.
func SafePath(p string) bool {
	return len(p) <= 4096 && safePathRE.MatchString(p) && filepath.Clean(p) == p
}
