package host

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"sealab/internal/runner"
)

const (
	// UnitPrefix starts the name of a unit that Unit prints:
	// sealab-svc-<name>.container, which Quadlet makes the service
	// sealab-svc-<name>.service, with the container sealab-svc-<name>.
	UnitPrefix = "sealab-svc-"
	// SecretMount is where a service's container sees its secret's
	// directory, and SecretFile is the file in it that the program reads.
	SecretMount = "/run/sealab/secret"
	SecretFile  = "key"
	// DataMount is where a service's container sees its data directory,
	// such as a model's.
	DataMount = "/run/sealab/data"
	// CAFile is the host's bundle of certificate authorities, which the unit
	// of a service with a network mounts at the same path: the image of a
	// program holds only the program.
	CAFile = "/etc/ssl/certs/ca-certificates.crt"
	// StateDir holds the directory of each service of the host with a
	// state, by its name, below the user's state directory, %S, which is on
	// a disk.
	StateDir = "sealab/services"

	// maxArg bounds one argument of the program.
	maxArg = 1024
)

// UnitFile returns the name of the Quadlet file of the service called name.
func UnitFile(name string) string { return UnitPrefix + name + ".container" }

// UnitSpec is what Unit makes a unit of.
type UnitSpec struct {
	// Name is the service's name, a ValidName.
	Name string
	// Also is a second name that the program serves, a ValidName that is
	// not Name, or empty. The unit makes and mounts the directory of that
	// name as it does the service's own, and passes no flag for it: the
	// program learns the name from its own arguments, and binds the second
	// socket in that directory, where the Linker finds it.
	Also string
	// Calls is another service of the host that the program calls, a ValidName
	// that is neither Name nor Also, or empty. The unit makes the directory of
	// that name and mounts it read-only, and passes no flag for it. The program
	// can then make each call of that service, in any scope, because a service
	// trusts whatever reaches its socket: docs/realm-contract.md, "What a
	// service does", says which services it is for.
	Calls string
	// Image is the program's image, by its full name. Its entry point is the
	// program, which takes --name and --socket, and --key with a secret.
	Image string
	// Secret is the directory of the secret on the host, an absolute path
	// that SafePath takes, or empty for a program that takes no key.
	Secret string
	// Network gives the program podman's default network, and HostNetwork
	// the host's own, where localhost is the host. With neither, the
	// program has no network; it cannot have both.
	Network, HostNetwork bool
	// Data is a directory of the host that the program reads, an absolute
	// path that SafePath takes, or empty. The unit mounts it read-only at
	// DataMount.
	Data string
	// GPU gives the program the host's GPUs, and a writable root.
	GPU bool
	// State gives the program a directory of its own on the disk, the
	// directory StateDir of the user's state directory, and passes it as
	// --state.
	State bool
	// Args are the program's own arguments, after the unit's flags. They may
	// carry --key with a file directly below SecretMount, in place of the unit's.
	Args []string
}

// argRE is an argument that a unit carries as it is: no white space, no
// quote, no backslash, no % and no $, which systemd would split at, unquote
// or expand, and no ; or #. A * passes as it is: systemd expands no pattern
// of files in Exec, and a refspec's pattern of git has one.
var argRE = regexp.MustCompile(`^[A-Za-z0-9._/@+=:,*-]+$`)

// unitFlags are the program's flags that the unit sets. An argument that set
// one again would move the socket from where the Linker finds the service.
// The flag --key alone may follow, with the path of one file below the secret's
// mount: see programArgs.
var unitFlags = []string{"name", "socket", "key", "state"}

// programArgs checks the program's arguments of u. It returns them without
// the flag --key, and the path of the key file: the program's own,
// SecretMount/SecretFile, unless an argument names another file directly below
// SecretMount. A refusal names the place of an argument and never its value.
func programArgs(u UnitSpec) ([]string, string, error) {
	key := SecretMount + "/" + SecretFile
	var args []string
	named := false
	for i := 0; i < len(u.Args); i++ {
		a := u.Args[i]
		if len(a) > maxArg || !argRE.MatchString(a) {
			return nil, "", fmt.Errorf("the program's argument %d is empty, longer than %d bytes, or holds a character that a unit does not carry as it is: an argument has letters, digits and . _ / @ + = : , * - alone", i+1, maxArg)
		}
		f, ok := flagName(a)
		if !ok || !slices.Contains(unitFlags, f) {
			args = append(args, a)
			continue
		}
		if f != "key" {
			return nil, "", fmt.Errorf("the program's argument %d is the flag --%s, which the unit sets", i+1, f)
		}
		place := i + 1
		_, value, joined := strings.Cut(a, "=")
		if !joined && i+1 < len(u.Args) {
			i++
			value = u.Args[i]
		}
		switch {
		case u.Secret == "":
			return nil, "", fmt.Errorf("the program's argument %d is the flag --key, and the unit has no --secret to mount a file from", place)
		case named:
			return nil, "", fmt.Errorf("the program's argument %d is the flag --key, which an earlier argument gave already", place)
		case len(value) > maxArg || !argRE.MatchString(value):
			return nil, "", fmt.Errorf("the value of the program's flag --key, argument %d, is empty, longer than %d bytes, or holds a character that a unit does not carry as it is: an argument has letters, digits and . _ / @ + = : , * - alone", i+1, maxArg)
		case path.Dir(value) != SecretMount || path.Clean(value) != value:
			return nil, "", fmt.Errorf("the value of the program's flag --key, argument %d, is not the path of one file directly below %s/", i+1, SecretMount)
		}
		key, named = value, true
	}
	return args, key, nil
}

// Unit returns a Quadlet unit for the service of u. It refuses a value that
// could add a directive, a second argument or an expansion of systemd's to
// the unit. A refusal names the value's place and never the value: an
// argument can be a key that was pasted in the wrong place.
//
// The unit carries what a service of the host needs from systemd and podman:
// the mount of the service's own directory of the services, where its
// program binds its socket and the Linker finds it, and of the directory of
// a second name that the program serves; a read-only mount of the directory
// of a service that the program calls; a read-only root, no
// capability and no new privileges (with a GPU, AddDevice for all GPUs and
// a writable root: its start hooks write into the root); with a data
// directory, a read-only mount of it; no pull of the image; a read-only
// mount of the secret's
// directory, and of the host's certificates with a network; a directory on
// the disk with a state; no network without one; with a network of podman's,
// a wait for a default route of the host before each start; and restarts
// that never stop for good.
func Unit(u UnitSpec) (string, error) {
	if !ValidName(u.Name) {
		return "", fmt.Errorf("the name is not the name of a service of the host: parts of a letter and then letters, digits and underscores, joined by dots, at most %d bytes, and not starting with sealab in any case, but for %s and %s", MaxNameLength, TelemetryName, TelemetryReadName)
	}
	if u.Also != "" && (!ValidName(u.Also) || u.Also == u.Name) {
		return "", fmt.Errorf("--also is not the name of a second service of the host: a name in the form of the first, and not the first")
	}
	if u.Calls != "" && (!ValidName(u.Calls) || u.Calls == u.Name || u.Calls == u.Also) {
		return "", fmt.Errorf("--calls is not the name of another service of the host: a name in the form of the first, and neither the first nor that of --also")
	}
	if !runner.ValidImage(u.Image) {
		return "", fmt.Errorf("--image is not the full name of an image, such as localhost/sealab-svc-anthropic:dev")
	}
	if u.Network && u.HostNetwork {
		return "", fmt.Errorf("--network and --host-network are two networks, and a unit has one")
	}
	if u.Secret != "" && !SafePath(u.Secret) {
		return "", fmt.Errorf("--secret is not an absolute, clean path of letters, digits and . _ / @ + -")
	}
	if u.Data != "" && !SafePath(u.Data) {
		return "", fmt.Errorf("--data is not an absolute, clean path of letters, digits and . _ / @ + -")
	}
	args, key, err := programArgs(u)
	if err != nil {
		return "", err
	}

	own := "%t/" + ServicesDir + "/" + u.Name
	also := "%t/" + ServicesDir + "/" + u.Also
	calls := "%t/" + ServicesDir + "/" + u.Calls
	state := "%S/" + StateDir + "/" + u.Name
	exec := []string{"--name", u.Name, "--socket", own + "/" + SocketName}
	if u.Secret != "" {
		exec = append(exec, "--key", key)
	}
	if u.State {
		exec = append(exec, "--state", state)
	}
	exec = append(exec, args...)

	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	line("# The unit of the service %s of the host, which sealab host unit printed.", u.Name)
	line("# The program serves on %s/%s, where the Linker finds it.", own, SocketName)
	if u.Also != "" {
		line("# The program also serves the service %s, on %s/%s.", u.Also, also, SocketName)
	}
	line("# The operator owns this unit: systemd starts, supervises and restarts it.")
	line("")
	line("[Unit]")
	line("Description=sealab service %s", u.Name)
	line("# No limit on the rate of starts. With systemd's limit, a service that")
	line("# fails again and again ends failed, and only a person clears that; the")
	line("# growing delay below bounds the rate instead.")
	line("StartLimitIntervalSec=0")
	line("")
	line("[Container]")
	line("ContainerName=%s%s", UnitPrefix, u.Name)
	line("Image=%s", u.Image)
	line("# The image holds the program as its entry point, so Exec gives its arguments alone.")
	line("Exec=%s", strings.Join(exec, " "))
	line("# The service's own directory. The Linker's unit mounts it too, and so does the unit of a service that calls this one.")
	line("Volume=%s:%s", own, own)
	if u.Also != "" {
		line("# The directory of the second name that the program serves.")
		line("Volume=%s:%s", also, also)
	}
	if u.Calls != "" {
		line("# The directory of the service %s, which the program calls, read-only.", u.Calls)
		line("# The program can make each call of it, in any scope.")
		line("Volume=%s:%s:ro", calls, calls)
	}
	if u.Secret != "" {
		line("# The secret's directory, read-only and not copied. The mount is of the")
		line("# directory and not of the file: a new key that is renamed onto the file")
		line("# serves from the next call, and a mount of the file would pin the old one.")
		line("Volume=%s:%s:ro", u.Secret, SecretMount)
	}
	if u.Data != "" {
		line("# The data directory, read-only: a model that the program reads.")
		line("Volume=%s:%s:ro", u.Data, DataMount)
	}
	if u.State {
		line("# The program's directory on the disk, which no task mounts.")
		line("Volume=%s:%s", state, state)
	}
	if u.Network || u.HostNetwork {
		line("# The host's certificate authorities, which the image does not hold.")
		line("Volume=%s:%s:ro", CAFile, CAFile)
	}
	switch {
	case u.HostNetwork:
		line("# The host's network: localhost is the host.")
		line("Network=host")
	case !u.Network:
		line("Network=none")
	}
	if u.GPU {
		line("# The root stays writable: the GPU's start hooks write into the root, and a")
		line("# start fails on a read-only root.")
		line("AddDevice=nvidia.com/gpu=all")
	} else {
		line("ReadOnly=true")
	}
	line("DropCapability=all")
	line("NoNewPrivileges=true")
	line("# The host never pulls: an image that the host does not hold fails the start.")
	line("Pull=never")
	line("")
	line("[Service]")
	line("ExecStartPre=/usr/bin/mkdir -p -m 0700 %%t/%s", ServicesDir)
	line("ExecStartPre=/usr/bin/mkdir -p -m 0700 %s", own)
	if u.Also != "" {
		line("ExecStartPre=/usr/bin/mkdir -p -m 0700 %s", also)
	}
	if u.Calls != "" {
		line("ExecStartPre=/usr/bin/mkdir -p -m 0700 %s", calls)
	}
	if u.State {
		line("ExecStartPre=/usr/bin/mkdir -p -m 0700 %%S/%s", StateDir)
		line("ExecStartPre=/usr/bin/mkdir -p -m 0700 %s", state)
	}
	if u.Network {
		line("# podman makes the unit's network at the start, from the host's routes of")
		line("# that moment. At a boot, a start before the host has a default route gives")
		line("# the unit no route out until its next start. The wait has no bound of its")
		line("# own: systemd's limit on the time of a start ends it, and Restart=always")
		line("# starts the unit again.")
		line("ExecStartPre=/bin/sh -c 'until ip -4 route show default | grep -q . || ip -6 route show default | grep -q .; do sleep 1; done'")
	}
	line("# A restart after every end that a stop of systemd's did not make, with a")
	line("# delay that grows from 1 second to 60 seconds over 5 restarts.")
	line("Restart=always")
	line("RestartSec=1s")
	line("RestartSteps=5")
	line("RestartMaxDelaySec=60s")
	line("")
	line("[Install]")
	line("WantedBy=default.target")
	return b.String(), nil
}

// flagName returns the name of the flag that a sets, in the forms that Go's
// flag package reads: -name, --name, -name=value and --name=value.
func flagName(a string) (string, bool) {
	rest, ok := strings.CutPrefix(a, "--")
	if !ok {
		rest, ok = strings.CutPrefix(a, "-")
	}
	if !ok {
		return "", false
	}
	name, _, _ := strings.Cut(rest, "=")
	return name, true
}
