package gitservice

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// dnsName matches a DNS name.
var dnsName = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.?$`)

// validHost says whether h is a DNS name or an IP address. The address and
// the host of the remote enter the command of SSH, which git gives to a shell,
// so it takes no character that the shell or SSH reads as more than itself.
// A zone of an IPv6 address may hold any character, so it takes no zone.
func validHost(h string) bool {
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Zone() == ""
	}
	return len(h) <= 253 && dnsName.MatchString(h)
}

// otherRemote matches the start of a URL and of a remote of a helper of git,
// NAME::REST.
var otherRemote = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:(:|//)`)

// sshRemote gives the host and the port of a remote over SSH, in the two
// forms that git takes: [user@]host:path and ssh://[user@]host[:port]/path.
// The port is empty when the remote names none. ok is false for a remote that
// is not over SSH. It checks neither the host nor the port.
func sshRemote(remote string) (host, port string, ok bool) {
	if rest, found := strings.CutPrefix(remote, "ssh://"); found {
		authority, _, found := strings.Cut(rest, "/")
		if !found {
			return "", "", false
		}
		host = authority[strings.LastIndex(authority, "@")+1:]
		// A colon inside brackets belongs to an IPv6 address.
		if i := strings.LastIndex(host, ":"); i > strings.LastIndex(host, "]") && (strings.HasPrefix(host, "[") || strings.Count(host, ":") == 1) {
			host, port = host[:i], host[i+1:]
		}
	} else {
		if otherRemote.MatchString(remote) {
			return "", "", false
		}
		end := 0
		if strings.HasPrefix(remote, "[") || strings.Contains(remote, "@[") {
			end = max(strings.Index(remote, "]"), 0)
		}
		colon := strings.Index(remote[end:], ":")
		// A slash before the colon makes the remote a path.
		if colon < 0 || strings.Contains(remote[:end+colon], "/") {
			return "", "", false
		}
		host = remote[:end+colon]
		host = host[strings.LastIndex(host, "@")+1:]
	}
	return strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"), port, true
}

// dialOptions gives the options that c.Address adds to the command of SSH:
// SSH dials the address, and looks up the host key under the name that it
// looks up without them, HOST, or [HOST]:PORT for a port that is not 22.
func dialOptions(c Config) (string, error) {
	if c.Address == "" {
		return "", nil
	}
	if c.Key == "" {
		return "", errors.New("--address needs --key: without a key, the service gives git no command of SSH")
	}
	if !validHost(c.Address) {
		return "", fmt.Errorf("--address %q is no DNS name and no IP address", c.Address)
	}
	host, port, ok := sshRemote(c.Remote)
	if !ok {
		return "", errors.New("--address needs a remote [user@]host:path or ssh://[user@]host[:port]/path, and the remote is not over SSH")
	}
	if !validHost(host) {
		return "", fmt.Errorf("--address: the host %q of the remote is no DNS name and no IP address", host)
	}
	alias := host
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return "", fmt.Errorf("--address: the port %q of the remote is no number of a port", port)
		}
		if n != 22 {
			alias = fmt.Sprintf("[%s]:%d", host, n)
		}
	}
	return fmt.Sprintf(" -o 'HostName=%s' -o 'HostKeyAlias=%s'", c.Address, alias), nil
}
