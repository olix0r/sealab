// Package host holds what the programs of sealab know of the host: the names and
// the places that its units and its programs have, and the dial of the socket of
// a task. Package install, below, installs the units of the system.
package host

import (
	"path/filepath"
	"regexp"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

// CAFile is the host's bundle of certificate authorities.
const CAFile = "/etc/ssl/certs/ca-certificates.crt"

// TelemetryWriteName and TelemetryReadName are the names of today of the two
// halves of the telemetry service. A record and an image of an earlier version
// hold them.
const (
	TelemetryWriteName = "sealab.telemetry.write"
	TelemetryReadName  = "sealab.telemetry.read"
)

// MaxVolumeName bounds the name of a volume.
const MaxVolumeName = 48

// ValidVolumeName reports whether name can be the name of a volume: a service
// name of at most MaxVolumeName bytes that does not start with "sealab" in any
// case. The Runner marks what is its own by that prefix.
func ValidVolumeName(name string) bool {
	return len(name) <= MaxVolumeName &&
		service.ValidServiceName(name) &&
		!strings.HasPrefix(strings.ToLower(name), "sealab")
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
