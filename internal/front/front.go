// Package front is the front of each harness, which the binary sealab is under
// the name of the harness, and the command of the hooks that the front of
// claude gives its harness: see Run and Hook.
package front

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inbox"
	"tangled.org/olix0r.net/sealab/internal/proxy"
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
	// Kinds is a test's own table, with addresses of its own: nil gives
	// proxy.Kinds.
	Kinds []proxy.Kind
	// atInbox is a test's own step, which runs after the front made the
	// sockets of its inbox, "served", and before it removes them, "ending".
	atInbox func(step string)
}

// libexec is not on the path, so that a harness's name on the path is its front.
const libexec = "/usr/local/libexec/sealab"

func (c Config) withDefaults() Config {
	c.Libexec = cmp.Or(c.Libexec, libexec)
	c.Dir = cmp.Or(c.Dir, proxy.DefaultDir)
	if c.Kinds == nil {
		c.Kinds = proxy.Kinds
	}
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
	// inbox is the served name of the inbox of the task when this front serves
	// it, and its harness then reads it. Else it is empty.
	inbox string
}

// Run is the front of c.Name. With a task as its arguments it starts the
// vendor's program headless, and returns its status, or 2 for a task or a
// variable that it refuses, 126 for a program that cannot start, and 1 for any
// other failure before the harness. With any other arguments it replaces itself
// with that program.
func Run(c Config) int {
	c = c.withDefaults()
	h := harnesses[c.Name]
	program := filepath.Join(c.Libexec, c.Name)
	fail := func(status int, err error) int {
		fmt.Fprintf(os.Stderr, "%s: %v\n", c.Name, err)
		return status
	}
	cannotStart := func(err error) int {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return fail(126, fmt.Errorf("cannot start %s: %w", program, err))
	}
	// replace returns only when it fails.
	replace := func(args, env []string) int {
		return cannotStart(syscall.Exec(program, append([]string{c.Name}, args...), env))
	}

	s := &session{Config: c}
	switch {
	case len(c.Args) == 1 && !strings.HasPrefix(c.Args[0], "-"):
		s.task = c.Args[0]
	case len(c.Args) == 2 && c.Args[0] == "--":
		s.task = c.Args[1]
	default:
		return replace(c.Args, c.Environ)
	}
	if err := h.check(s); err != nil {
		return fail(2, err)
	}
	i := slices.IndexFunc(c.Kinds, func(k proxy.Kind) bool { return k.Name == h.kind })
	s.kind = c.Kinds[i]
	network, address := s.kind.Network, s.kind.LocalAddress(c.Dir)
	conn, err := net.DialTimeout(network, address, time.Second)
	if err != nil {
		return fail(1, fmt.Errorf("the proxy serves no address of the kind %s: the realm needs the service %s", s.kind.Name, s.kind.DefaultService))
	}
	conn.Close()
	// From here a signal waits for the harness, so that what the front makes,
	// the sockets of the inbox among it, is removed after the harness. The
	// front takes the signals before it makes anything, and stops after it
	// removed everything. An exec resets the signals.
	signals := make(chan os.Signal, 4)
	if h.filter != nil {
		signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
		defer signal.Stop(signals)
	}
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
	if h.filter == nil {
		if err := nullInput(); err != nil {
			return fail(1, err)
		}
		return replace(args, env)
	}

	events, w, err := os.Pipe()
	if err != nil {
		return fail(1, err)
	}
	defer events.Close()
	// A nil Stdin is /dev/null: an open pipe costs a harness a wait.
	cmd := &exec.Cmd{Path: program, Args: append([]string{c.Name}, args...), Env: env, Stdout: w, Stderr: os.Stderr}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return cannotStart(err)
	}
	go func() {
		for sig := range signals {
			cmd.Process.Signal(sig)
		}
	}()
	follow(events, h.filter())
	cmd.Wait()
	if ws := cmd.ProcessState.Sys().(syscall.WaitStatus); ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return cmd.ProcessState.ExitCode()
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
