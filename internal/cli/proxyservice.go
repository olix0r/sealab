package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/proxy"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

// proxyServiceName is the command that serves the address of one service.
const proxyServiceName = "sealab proxy"

// proxyAt are the addresses of "sealab proxy": a test gives its own.
var proxyAt = struct {
	dir, otlp string
	kinds     []proxy.Kind
}{kinds: proxy.Kinds}

const proxyServiceLine = "Serve the address of one service while a command runs."

var proxyServiceHelp = proxyServiceLine + `

Asks the realm for the service at PATH, and serves the local address of the
protocol that the service declares, while COMMAND runs. The protocol chooses the
address and grants nothing. An address that another proxy of the task serves for
PATH already is left to it. COMMAND has the standard streams, the terminal and
the environment of "sealab proxy", and gets its signals.

The address of each protocol:

` + proxyServiceAddresses() + `
Examples:
  sealab proxy /s/messages -- curl --unix-socket ` + proxy.DefaultDir + `/anthropic.sock http://localhost/v1/messages -d @request.json
  sealab proxy /s/telemetry -- ./exporter

Usage:
  sealab proxy PATH [--] COMMAND [ARG]...

Exit status: that of COMMAND, or 128 and the number of the signal that ended
it. Before COMMAND starts: 1 for a PATH that the realm does not hold, or whose
protocol has no address, and for an address that cannot be made, 2 for a
misuse, 126 for a COMMAND that cannot start, and 127 for one that is not found.

Options:
` + helpOption

func proxyServiceAddresses() string {
	var b strings.Builder
	for _, k := range proxy.Kinds {
		fmt.Fprintf(&b, "  %-34s %s %s\n", k.Protocol, k.Network, proxyAddress(k))
	}
	fmt.Fprintf(&b, "  %-34s tcp %s\n", otlp.Protocol, proxy.OTLPAddress)
	return b.String()
}

// parseProxyService reads PATH [--] COMMAND [ARG]...; its error is a misuse.
func parseProxyService(args []string) (path string, command []string, err error) {
	if len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "--" {
		return "", nil, usagef("unknown option %s", args[0])
	}
	if len(args) > 1 {
		command = args[1:]
		if command[0] == "--" {
			command = command[1:]
		}
	}
	if len(command) == 0 {
		return "", nil, usagef("proxy needs PATH and COMMAND")
	}
	return args[0], command, nil
}

// runProxyService runs "sealab proxy PATH [--] COMMAND [ARG]...".
func runProxyService(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv Getenv) int {
	if len(args) > 0 && isHelp(args[0]) {
		fmt.Fprint(stdout, proxyServiceHelp)
		return 0
	}
	named, command, err := parseProxyService(args)
	if err != nil {
		return report(err, false, usageOf(proxyServiceHelp), stdout, stderr)
	}
	fail := func(status int, err error) int {
		fmt.Fprintf(stderr, "%s: %s\n", proxyServiceName, oneLine(err.Error()))
		return status
	}
	// COMMAND reads and writes the caller's own streams, with no copy between.
	out, ok1 := stdout.(*os.File)
	errOut, ok2 := stderr.(*os.File)
	if !ok1 || !ok2 {
		return fail(1, errors.New("it needs files for its standard output and standard error"))
	}
	program, status, err := lookCommand(command[0])
	if status == 127 {
		// The line of lookCommand speaks of the arguments of a task.
		err = fmt.Errorf("COMMAND, %.40q, is no program of the image", command[0])
	}
	if err != nil {
		return fail(status, err)
	}
	path := find.URL(named)
	if p, err := paths.Parse(path); err != nil || p.Local() {
		return fail(1, fmt.Errorf("%q is not a path", named))
	}
	ctx := context.Background()
	trace, _ := getenv(service.TraceEnv)
	sock := RealmSocket(getenv)
	protocol, err := proxy.Protocol(ctx, sock, trace, path)
	if err != nil {
		return fail(1, err)
	}
	var signals chan os.Signal
	stopSignals := func() {}
	defer func() { stopSignals() }()
	takeSignals := func() { signals, stopSignals = proxy.NotifyChild() }
	local := proxy.Local{
		Socket: sock, Trace: trace, Dir: proxyAt.dir, OTLPAddress: proxyAt.otlp,
		BeforeListen: takeSignals,
	}
	i := slices.IndexFunc(proxyAt.kinds, func(k proxy.Kind) bool { return k.Protocol == protocol })
	switch {
	case protocol == "":
		return fail(1, fmt.Errorf("%s states no protocol, so it has no local address", path))
	case i >= 0:
		local.Kind, local.Path = &proxyAt.kinds[i], path
	case protocol == otlp.Protocol:
		local.Telemetry = path
	default:
		return fail(1, fmt.Errorf("%s has the protocol %s, which has no local address", path, protocol))
	}
	served, err := local.Serve(ctx)
	defer served.Close()
	if errors.Is(err, proxy.ErrNoService) {
		// The realm lost the name since the read of its protocol.
		err = fmt.Errorf("this realm holds no name %s", path)
	}
	if err != nil {
		return fail(1, err)
	}
	if signals == nil {
		takeSignals()
	}
	cmd := &exec.Cmd{Path: program, Args: command}
	// A nil *os.File in an io.Reader of exec.Cmd is not nil.
	if f, ok := stdin.(*os.File); ok && f != nil {
		cmd.Stdin = f
	}
	cmd.Stdout, cmd.Stderr = out, errOut
	select {
	case sig := <-signals:
		// A stop that came before the command starts nothing.
		if s := sig.(syscall.Signal); s == syscall.SIGTERM || s == syscall.SIGINT || s == syscall.SIGQUIT {
			return 128 + int(s)
		}
	default:
	}
	if err := cmd.Start(); err != nil {
		return fail(126, fmt.Errorf("cannot start %.40q: %w", command[0], cmp.Or(errors.Unwrap(err), err)))
	}
	ws := proxy.Await(cmd, signals)
	if ws.Signaled() || ws.ExitStatus() != 0 {
		served.WriteNotes(stderr)
	}
	served.Close()
	return proxy.EndAs(ws)
}
