// Package rex opens the view of a task, of what it prints, of a realm, of the
// host, of the usage, of a trace or of a span in a pane of Rex, a terminal multiplexer, by the program rex, and
// closes a pane. It holds no state: the caller keeps the panes that it opened.
package rex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// ErrAbsent says that Rex is not here: no pane of Rex holds this process,
// or no program rex is on the path.
var ErrAbsent = errors.New("Rex is not here: REX_BLOCK is empty or no program rex is on the path")

// ErrGone says that rex ended with the status 3: the pane that the call
// names does not exist.
var ErrGone = errors.New("the pane is gone")

// Rex is the program rex, run from the pane Block.
type Rex struct {
	// Bin is the absolute path of rex, Block is the pane of this process,
	// Program is the absolute path of the program that a new pane runs, and
	// Socket is the absolute path of the socket that the program reads.
	Bin, Block, Program, Socket string
	// Timeout bounds each call.
	Timeout time.Duration
	// Connect says that the switch of connect/v1 is on: a new pane has the
	// environment of Rex's server, so Open gives it the variable.
	Connect bool
}

// CallTimeout bounds a call of rex.
const CallTimeout = 5 * time.Second

// Find returns the Rex of this process, or ErrAbsent. It reads REX_BLOCK and
// PATH with getenv, so that a test gives both.
func Find(getenv func(string) (string, bool), program, socket string) (*Rex, error) {
	block, _ := getenv("REX_BLOCK")
	if block == "" {
		return nil, ErrAbsent
	}
	path, _ := getenv("PATH")
	for _, dir := range filepath.SplitList(path) {
		bin := filepath.Join(dir, "rex")
		if info, err := os.Stat(bin); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 && filepath.IsAbs(bin) {
			on, _ := getenv(connectclient.SwitchEnv)
			return &Rex{Bin: bin, Block: block, Program: program, Socket: socket, Timeout: CallTimeout, Connect: connectclient.Enabled(on)}, nil
		}
	}
	return nil, ErrAbsent
}

// The kinds of a View.
const (
	Task  = "task"
	Realm = "realm"
	// Host is the view of the root on the host, the realm "/": it has no ID.
	Host = "host"
	// Trace is the view of a trace: its ID is the trace's, and Span, when
	// there is one, is the span that starts selected.
	Trace = "trace"
	// Span is the view of one span: its ID is the trace's, and Span is the
	// span's.
	Span = "span"
	// Output is the view of what a task prints: its ID is the task's.
	Output = "output"
	// Usage is the view of the model calls of a realm: its ID is the realm's,
	// or empty for the host. UsageTask is the same for the task of its ID.
	Usage     = "usage"
	UsageTask = "usage task"
	// Service is the view of a service: its ID is the name that a realm
	// holds, and Realm is the id of that realm, or empty for the host's path.
	Service = "service"
	// Top is the view of "sealab top": its ID is the id of the realm that it
	// starts at, or empty for the whole host.
	Top = "top"
)

// View is what a pane shows: the Kind, and the ID of the task, of the realm
// or of the trace. Host has no ID, Top and Usage have the id of a realm or
// none, and UsageTask has the id of a task. An ID is an id, never a name or a
// label, which a sender writes. Span is the id of a span of a trace, or empty;
// the view of a span needs it.
type View struct {
	Kind, ID, Span string
	// Realm is the id of the realm that holds the name of a view of a
	// service, or empty for the host.
	Realm string
	// Window is the window of a view of the usage: 1h, 24h or all, or empty
	// for the view's own.
	Window string
}

// IsTraceID says that id is 32 hexadecimal digits, not all zeros: the form
// of a trace id in traceparent and in OTLP.
func IsTraceID(id string) bool { return isHex(id, 32) }

// IsSpanID says that id is 16 hexadecimal digits, not all zeros.
func IsSpanID(id string) bool { return isHex(id, 16) }

// IsPaneID says that id is a pane as "rex" prints it: "block:" and a UUID.
// A label is no pane id: any program writes a label.
func IsPaneID(id string) bool {
	uuid, ok := strings.CutPrefix(id, "block:")
	groups := strings.Split(uuid, "-")
	if !ok || len(groups) != 5 {
		return false
	}
	for i, n := range []int{8, 4, 4, 4, 12} {
		if len(groups[i]) != n || !isHexDigits(groups[i]) {
			return false
		}
	}
	return true
}

func isHex(id string, n int) bool {
	return len(id) == n && strings.Trim(id, "0") != "" && isHexDigits(id)
}

func isHexDigits(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// check says why the view cannot open: the ids of a trace, of a span and of
// the realm of "sealab top" have no other form than the one that the commands
// take, so no text of a sender reaches the command or the label.
func (v View) check() error {
	if v.Kind == Top && v.ID != "" && !service.ValidID(v.ID) {
		return errors.New("the realm id is not 1 to 32 lower-case letters and digits")
	}
	switch v.Kind {
	case Service:
		if _, err := paths.Parse(find.URL(v.ID)); err != nil {
			return errors.New("the service name is not a path")
		}
		if v.Realm != "" && !service.ValidID(v.Realm) {
			return errors.New("the realm id is not 1 to 32 lower-case letters and digits")
		}
	case Usage, UsageTask:
		if v.Kind == UsageTask && v.ID == "" || v.ID != "" && !service.ValidID(v.ID) {
			return errors.New("the id of the realm or of the task is not 1 to 32 lower-case letters and digits")
		}
		if !slices.Contains([]string{"", "1h", "24h", "all"}, v.Window) {
			return errors.New("the window is not 1h, 24h or all")
		}
	}
	if v.Kind != Trace && v.Kind != Span {
		return nil
	}
	if !IsTraceID(v.ID) {
		return errors.New("the trace id is not 32 hexadecimal digits")
	}
	if (v.Span != "" || v.Kind == Span) && !IsSpanID(v.Span) {
		return errors.New("the span id is not 16 hexadecimal digits")
	}
	return nil
}

// label is the label of the pane.
func (v View) label() string {
	switch v.Kind {
	case Host:
		return Realm + " /"
	case Top:
		return strings.TrimSpace(v.Kind + " " + v.ID)
	case Usage:
		return Usage + " " + cmp.Or(v.ID, Host)
	case UsageTask:
		return Usage + " " + v.ID
	case Trace:
		return Trace + " " + v.ID[:8]
	case Span:
		return Span + " " + v.Span[:8]
	}
	return v.Kind + " " + v.ID
}

// command is the arguments of the program that the pane runs.
func (v View) command() []string {
	switch v.Kind {
	case Host:
		return []string{"view", "realm"}
	case Top:
		return slices.DeleteFunc([]string{Top, v.ID}, func(s string) bool { return s == "" })
	case Usage, UsageTask:
		args := []string{"view", Usage}
		if v.Window != "" {
			args = append(args, "--window", v.Window)
		}
		if v.Kind == UsageTask {
			args = append(args, "--task")
		}
		if v.ID != "" {
			args = append(args, v.ID)
		}
		return args
	case Trace:
		if v.Span != "" {
			return []string{"view", "trace", v.ID, "--span", v.Span}
		}
	case Span:
		return []string{"view", "span", v.ID, v.Span}
	case Service:
		if v.Realm != "" {
			return []string{"view", Service, v.ID, "--realm", v.Realm}
		}
	}
	return []string{"view", v.Kind, v.ID}
}

// Open opens the view v in a new pane, with no focus, and returns the new
// pane. where is "right" or "below", which split the pane near, a pane id, or
// the pane of this process when near is empty, or "tab", which makes a new tab.
func (r *Rex) Open(ctx context.Context, where, near string, v View) (string, error) {
	if err := v.check(); err != nil {
		return "", err
	}
	if near != "" && !IsPaneID(near) {
		return "", errors.New("the pane to split is not a pane id")
	}
	args := []string{"run", "-s", r.Block}
	if where != "tab" {
		if near == "" {
			near = r.Block
		}
		args = []string{"split", "-s", near, "-b", near, "--split=" + where}
	}
	args = append(args, "--focus=false", "--json", "--label", v.label(), "--env", "SEALAB_SOCKET="+r.Socket)
	if r.Connect {
		args = append(args, "--env", connectclient.SwitchEnv+"=1")
	}
	args = append(args, "--", r.Program)
	args = append(args, v.command()...)
	out, err := r.call(ctx, args)
	if err != nil {
		return "", err
	}
	var answer struct {
		BlockIDs []string `json:"block_ids"`
	}
	if err := json.Unmarshal(out, &answer); err != nil || len(answer.BlockIDs) == 0 || !strings.HasPrefix(answer.BlockIDs[0], "block:") {
		return "", fmt.Errorf("rex %s gave no new pane", args[0])
	}
	return answer.BlockIDs[0], nil
}

// Focus gives the focus to pane.
func (r *Rex) Focus(ctx context.Context, pane string) error {
	_, err := r.call(ctx, []string{"block", "focus", pane})
	return err
}

// Close closes pane, which must be a pane id. A pane that does not exist is
// ErrGone.
func (r *Rex) Close(ctx context.Context, pane string) error {
	if !IsPaneID(pane) {
		return errors.New("the pane to close is not a pane id")
	}
	_, err := r.call(ctx, []string{"block", "close", pane})
	return err
}

// call runs rex with args, and returns what it wrote on standard output.
func (r *Rex) call(ctx context.Context, args []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &limited{b: &stderr}
	// A child of rex may hold the pipes after rex is killed.
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return stdout.Bytes(), nil
	case ctx.Err() != nil:
		return nil, fmt.Errorf("rex %s did not end in %s", args[0], r.Timeout)
	case errors.As(err, &exit) && exit.ExitCode() == 3:
		if why := oneLine(stderr.String()); why != "" {
			return nil, fmt.Errorf("%w: %s", ErrGone, why)
		}
		return nil, ErrGone
	case errors.As(err, &exit):
		return nil, fmt.Errorf("rex %s failed: %s", args[0], oneLine(stderr.String()))
	}
	return nil, fmt.Errorf("rex does not start: %w", err)
}

// limited keeps the first bytes that it is given, and takes the rest.
type limited struct{ b *bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := 4096 - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// maxLine is the most characters of a line of rex's standard error in a
// message.
const maxLine = 200

// oneLine returns the first line of text, with "?" in the place of each
// control character, cut to maxLine characters.
func oneLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	line = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '?'
		}
		return r
	}, line)
	if r := []rune(line); len(r) > maxLine {
		return string(r[:maxLine-1]) + "…"
	}
	return line
}
