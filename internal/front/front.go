// Package front is the front of each harness, which the binary sealab is under
// the name of the harness, and the command of the hooks that the front of
// claude gives its harness: see Run and Hook. A front serves the addresses that
// its harness calls, as internal/proxy does, and each front has its own.
package front

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/inbox"
	"tangled.org/olix0r.net/sealab/internal/proxy"
	"tangled.org/olix0r.net/sealab/service"
)

// Config is one run of a front.
type Config struct {
	// Name is the name of the harness, a key of harnesses.
	Name string
	// Args are the arguments after the name, and Environ the environment.
	Args, Environ []string
	// Libexec holds the vendors' programs; libexec when "".
	Libexec string
	// Dir holds the local addresses; proxy.DefaultDir when "".
	Dir string
	// ServeDir is the directory of the served names; service.ServeDir when "".
	ServeDir string
	// Socket is the realm socket; that of a task when "".
	Socket string
	// atInbox is a test's own step, which runs after the front made the
	// sockets of its inbox, "served", and before it removes them, "ending".
	atInbox func(step string)
	// getuid is a test's own user; os.Getuid when nil.
	getuid func() int
}

// taskSocket is the realm socket of a task.
const taskSocket = "/run/sealab/sealab.sock"

// libexec is not on the path, so that a harness's name on the path is its front.
const libexec = "/usr/local/libexec/sealab"

func (c Config) withDefaults() Config {
	c.Libexec = cmp.Or(c.Libexec, libexec)
	if c.getuid == nil {
		c.getuid = os.Getuid
	}
	c.Dir = cmp.Or(c.Dir, proxy.DefaultDir)
	c.Socket = cmp.Or(c.Socket, taskSocket)
	return c
}

// Names are the names of the fronts, sorted.
func Names() []string {
	return slices.Sorted(maps.Keys(harnesses))
}

// Is says whether name is the name of a front.
func Is(name string) bool {
	_, ok := harnesses[name]
	return ok
}

// session is what a front needs to start its harness with a task.
type session struct {
	Config
	task string
	kind proxy.Kind
	// address is the address of the kind: that which this front serves, or the
	// kind's own when it serves none. otlp is the address of OTLP that this
	// front serves, or "".
	address, otlp string
	// inbox is the served name of the inbox of the task when this front serves
	// it, and its harness then reads it. Else it is empty.
	inbox string
}

// Run is the front of c.Name. It serves an address of its own for the harness's
// kind, and one for OTLP. With a task as
// its arguments it starts the vendor's program headless, and returns its
// status, or 2 for a task or a variable that it refuses, 127 for no program,
// 126 for a program that cannot start, and 1 for any other failure before the
// harness. With any other arguments it starts that program with its own
// streams and terminal, and returns or ends as the program does. A front that
// has nothing to serve or to read replaces itself with the program. The program
// gets the settings of its harness for the variables that are not there.
//
// Run is the first thing that the program does: a front that was started with
// the stops of a terminal blocked starts again (proxy.UnblockStops).
func Run(c Config) int {
	proxy.UnblockStops()
	c = c.withDefaults()
	h := harnesses[c.Name]
	fail := func(status int, err error) int {
		fmt.Fprintf(os.Stderr, "%s: %v\n", c.Name, err)
		return status
	}
	s := &session{Config: c}
	program, ok := s.program()
	if !ok {
		return fail(127, fmt.Errorf("this image holds no %s: install %s in the image, on its PATH", c.Name, h.product))
	}
	s.kind, _ = proxy.Lookup(h.kind)
	s.fill(h.settings(s))
	cannotStart := func(err error) int {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		// The system gives this error also for a program whose loader is absent.
		if errors.Is(err, fs.ErrNotExist) {
			err = fmt.Errorf("%w, or the C library or the interpreter that it needs is not in the image", err)
		}
		return fail(126, fmt.Errorf("cannot start %s: %w", program, err))
	}

	headless := true
	switch {
	case len(c.Args) == 1 && !strings.HasPrefix(c.Args[0], "-"):
		s.task = c.Args[0]
	case len(c.Args) == 2 && c.Args[0] == "--":
		s.task = c.Args[1]
	default:
		headless = false
	}
	if headless {
		if err := h.check(s); err != nil {
			return fail(2, err)
		}
	}
	path, err := s.kind.Path(s.Environ)
	kind := &s.kind
	if err != nil {
		if headless {
			return fail(2, err)
		}
		kind = nil
	}

	// From the first thing that the front makes, a signal waits for the
	// harness, so that what the front makes, the sockets of its addresses and of
	// the inbox among it, is removed after the harness. An exec resets the
	// signals.
	var signals chan os.Signal
	stopSignals := func() {}
	takeSignals := func() {
		if signals == nil {
			signals, stopSignals = proxy.NotifyChild()
			// Package service and the servers of the addresses log what fails.
			// The terminal is the harness's own, and such a line would break
			// its screen.
			slog.SetDefault(slog.New(slog.DiscardHandler))
		}
	}
	defer func() { stopSignals() }()
	served, err := proxy.Local{
		Socket: c.Socket, Trace: s.value(service.TraceEnv), Dir: c.Dir,
		Kind: kind, Path: path,
		Telemetry: find.TelemetryWrite.Path, Private: true,
		Stderr: os.Stderr, BeforeListen: takeSignals,
	}.Serve(context.Background())
	defer served.Close()
	switch {
	case err == nil || kind == nil:
	case !headless:
		// The program starts all the same, and a line says so only for an
		// address that its calls would reach.
		if errors.Is(err, proxy.ErrNoAddress) {
			fmt.Fprintf(os.Stderr, "%s: %v\n", c.Name, err)
		}
	case errors.Is(err, proxy.ErrNoService):
		return fail(1, fmt.Errorf("the proxy serves no address of the kind %s: the realm needs the service %s", s.kind.Name, path))
	default:
		return fail(1, err)
	}
	s.address, s.otlp = cmp.Or(served.Address, s.kind.LocalAddress(s.Dir)), served.OTLP
	s.fill(h.addresses(s))

	filtered := headless && h.filter != nil
	if !served.Serving() && !filtered {
		if headless {
			if err := nullInput(); err != nil {
				return fail(1, err)
			}
		}
		args, env := c.Args, s.Environ
		if headless {
			var cleanup func()
			if args, env, cleanup, err = h.start(s); err != nil {
				return fail(1, err)
			}
			defer cleanup()
		}
		stopSignals()
		select {
		case sig := <-signals:
			// A stop that came during the look at the addresses.
			if sig == syscall.SIGTERM || sig == syscall.SIGINT || sig == syscall.SIGQUIT {
				return 128 + int(sig.(syscall.Signal))
			}
		default:
		}
		// Exec returns only when it fails.
		return cannotStart(syscall.Exec(program, append([]string{c.Name}, args...), env))
	}
	takeSignals()

	cmd := &exec.Cmd{Path: program, Args: append([]string{c.Name}, c.Args...), Env: s.Environ, Stderr: os.Stderr}
	var events, w *os.File
	switch {
	case !headless:
		cmd.Stdin, cmd.Stdout = os.Stdin, os.Stdout
		if h.other != nil && served.Address != "" {
			cmd.Args = append([]string{c.Name}, h.other(s, c.Args)...)
		}
	default:
		if h.inbox {
			end, err := s.serveInbox()
			if err != nil {
				return fail(1, err)
			}
			defer end()
			if c.atInbox != nil {
				c.atInbox("served")
				defer c.atInbox("ending")
			}
		}
		args, env, cleanup, err := h.start(s)
		if err != nil {
			return fail(1, err)
		}
		defer cleanup()
		// A nil Stdin is /dev/null: an open pipe costs a harness a wait.
		cmd.Args, cmd.Env, cmd.Stdout = append([]string{c.Name}, args...), env, os.Stdout
		if filtered {
			if events, w, err = os.Pipe(); err != nil {
				return fail(1, err)
			}
			defer events.Close()
			cmd.Stdout = w
		}
	}
	err = cmd.Start()
	if w != nil {
		w.Close()
	}
	if err != nil {
		return cannotStart(err)
	}
	followed := make(chan struct{})
	go func() {
		defer close(followed)
		if filtered {
			follow(events, h.filter())
		}
	}()
	ws := proxy.Await(cmd, signals)
	<-followed
	status := ws.ExitStatus()
	if ws.Signaled() {
		status = 128 + int(ws.Signal())
	}
	if status != 0 {
		served.WriteNotes(os.Stderr)
	}
	if headless {
		return status
	}
	served.Close()
	return proxy.EndAs(ws)
}

// serveInbox serves the inbox of the task, unless its local address is there
// already, as when the harness of an agent starts another. That inbox is of the
// front that serves it: a second server would replace its sockets and remove
// them at its end, and a harness with its hooks would take its messages. It
// notes the name of the inbox that this front serves.
func (s *session) serveInbox() (end func(), err error) {
	local := filepath.Join(s.Dir, "inbox.sock")
	there := func() bool {
		info, err := os.Stat(local)
		return err == nil && info.Mode().Type() == os.ModeSocket
	}
	if there() {
		return func() {}, nil
	}
	name, err := inbox.Name(s.value(inbox.Var))
	if err != nil {
		return nil, err
	}
	// Package service logs a delivery and a span that fail. The terminal is the
	// harness's own, and such a line would break its screen.
	slog.SetDefault(slog.New(slog.DiscardHandler))
	end, err = inbox.Serve(inbox.Config{ServeDir: s.ServeDir, Dir: s.Dir, Name: name, Prefix: s.Name, Stderr: os.Stderr})
	if err != nil {
		return nil, err
	}
	// Serve makes no address when the directory of the served names is not there.
	if there() {
		s.inbox = name
	}
	return end, nil
}

// follow reads the harness's events, one on each line, until every process that
// holds the harness's standard output has closed it.
func follow(events io.Reader, event func(line string)) {
	r := bufio.NewReader(events)
	for {
		line, err := r.ReadString('\n')
		if line != "" {
			event(strings.TrimSuffix(line, "\n"))
		}
		if err != nil {
			return
		}
	}
}

// nullInput makes /dev/null the standard input of the process, for the program
// that replaces it.
func nullInput() error {
	fd, err := syscall.Open(os.DevNull, syscall.O_RDONLY, 0)
	if err != nil || fd == 0 {
		return err
	}
	defer syscall.Close(fd)
	return syscall.Dup3(fd, 0, 0)
}

// program returns the vendor's program: the first of that of Libexec, those
// that PATH names and that of $HOME/.local/bin that can run, and else the first
// that is there. The front skips itself and each link that leads to a file
// named sealab, or it would start itself without end.
func (s *session) program() (string, bool) {
	candidates := []string{filepath.Join(s.Libexec, s.Name)}
	for _, dir := range filepath.SplitList(s.value("PATH")) {
		if filepath.IsAbs(dir) {
			candidates = append(candidates, filepath.Join(dir, s.Name))
		}
	}
	if home := s.value("HOME"); filepath.IsAbs(home) {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", s.Name))
	}
	self, _ := os.Stat("/proc/self/exe")
	first := ""
	for _, path := range candidates {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() || os.SameFile(info, self) {
			continue
		}
		if target, err := filepath.EvalSymlinks(path); err != nil || filepath.Base(target) == "sealab" {
			continue
		}
		if info.Mode()&0o111 != 0 {
			return path, true
		}
		first = cmp.Or(first, path)
	}
	return first, first != ""
}

// fill adds to the environment each setting, NAME=VALUE, whose variable it
// lacks, so that a variable of the task, the realm or the image wins.
func (s *session) fill(settings []string) {
	env := slices.Clip(s.Environ)
	for _, setting := range settings {
		key, _, _ := strings.Cut(setting, "=")
		if _, ok := lookup(s.Environ, key); !ok {
			env = append(env, setting)
		}
	}
	s.Environ = env
}

// lookup returns the value of the variable key, the last one when it is there
// twice, and whether it is there.
func lookup(environ []string, key string) (value string, ok bool) {
	for _, e := range environ {
		if v, found := strings.CutPrefix(e, key+"="); found {
			value, ok = v, true
		}
	}
	return value, ok
}

func (s *session) value(key string) string {
	v, _ := lookup(s.Environ, key)
	return v
}

// with is the environment with the variable key set to value.
func (s *session) with(key, value string) []string {
	env := slices.DeleteFunc(slices.Clone(s.Environ), func(e string) bool { return strings.HasPrefix(e, key+"=") })
	return append(env, key+"="+value)
}
