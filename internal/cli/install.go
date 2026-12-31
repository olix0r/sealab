package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab"
	"tangled.org/olix0r.net/sealab/internal/host/install"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/printable"
	"tangled.org/olix0r.net/sealab/internal/version"
)

// "host install" and "host uninstall" act on the host: they run programs of
// the host and ask the Linker on the host's socket, and never the socket of a
// realm.

const (
	// installWait bounds the wait for the Linker after its start, and
	// installPause is the time between two asks.
	installWait  = 90 * time.Second
	installPause = 500 * time.Millisecond
)

func installVerbs() []*verb {
	hints := map[string]string{"realm": "it sets up the host, outside every realm"}
	return []*verb{
		{command{noun: "host", verb: "install", flags: map[string]kind{"dry-run": boolFlag, "no-telemetry": boolFlag, "images": valueFlag}, hints: hints}, hostInstallHelp, hostInstall},
		{command{noun: "host", verb: "uninstall", flags: map[string]kind{"dry-run": boolFlag}, hints: hints}, hostUninstallHelp, hostUninstall},
	}
}

// The stand-ins of a test take the place of these.
var (
	installRun  install.Run = runProgram
	installRoot             = ""
)

// installStore is the store of Nix.
const installStore = "/nix/store"

// runProgram runs a program of the host. A failure holds the end of its
// standard error and never its standard output, which can hold the command
// line of a task, with its variables.
func runProgram(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		said := strings.TrimSpace(errb.String())
		if len(said) > 2000 {
			said = said[len(said)-2000:]
		}
		if said != "" {
			err = fmt.Errorf("%w: %s", err, said)
		}
		return out.String(), err
	}
	return out.String(), nil
}

// theHost is the host of the user who runs the command.
func theHost(getenv Getenv, step func(string)) (*install.Host, error) {
	env := func(name string) string {
		v, _ := getenv(name)
		return v
	}
	home, runtime := env("HOME"), env("XDG_RUNTIME_DIR")
	if home == "" || runtime == "" {
		return nil, failf("unavailable", "HOME or XDG_RUNTIME_DIR is not set: run this as the user of sealab, in a login session")
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return nil, failf("unavailable", "cannot find the file of this binary: %v", err)
	}
	// LookPath refuses a program that a relative directory of PATH gives, and
	// the path that it was called by is then unknown.
	called, err := exec.LookPath(os.Args[0])
	if err == nil {
		called, err = filepath.Abs(called)
	}
	if err != nil {
		called = ""
	}
	name := env("USER")
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	config, state := env("XDG_CONFIG_HOME"), env("XDG_STATE_HOME")
	if config == "" {
		config = filepath.Join(home, ".config")
	}
	if state == "" {
		state = filepath.Join(home, ".local", "state")
	}
	// The Runner's unit names runsc by the path of the PATH, as it is: a
	// directory of links keeps its path through an update of runsc.
	runsc, err := exec.LookPath("runsc")
	if err == nil {
		runsc, err = filepath.Abs(runsc)
	}
	if err != nil {
		runsc = ""
	}
	return &install.Host{
		Build: version.Current(), Exe: exe, Called: called, Store: installStore, Runsc: runsc,
		ConfigHome: config, StateHome: state, RuntimeDir: runtime,
		UID: os.Getuid(), User: name,
		Root: installRoot, Run: installRun,
		Linker: hostLinker{filepath.Join(runtime, hostSocketTail)},
		Check: func() error {
			err := linker.Check(linker.CheckConfig{StateDir: filepath.Join(state, "sealab", "state")})
			if errors.Is(err, linker.ErrNoCheck) {
				return nil
			}
			return err
		},
		RunnerUnit: sealab.RunnerUnit, LinkerUnit: sealab.LinkerUnit, TelemetryUnit: sealab.TelemetryUnit,
		Step: step, Wait: installWait, Pause: installPause,
	}, nil
}

func hostInstall(c *client, a *args) error {
	if err := c.cmd.noArgs(a, ""); err != nil {
		return err
	}
	o := install.Options{DryRun: a.bools["dry-run"], NoTelemetry: a.bools["no-telemetry"], Images: a.vals["images"]}
	if o.Images != "" {
		dir, err := filepath.Abs(o.Images)
		if err != nil {
			return usagef("--images: %v", err)
		}
		o.Images = dir
	}
	var steps []string
	var written error
	h, err := theHost(c.getenv, func(s string) {
		steps = append(steps, s)
		if !c.json {
			_, err := fmt.Fprintln(c.stdout, printable.Line(s))
			written = errors.Join(written, err)
		}
	})
	if err != nil {
		return err
	}
	if err := h.Install(c.ctx, o); err != nil {
		return c.installError("install", err)
	}
	if c.json {
		b, _ := json.Marshal(struct {
			DryRun bool     `json:"dry_run"`
			Steps  []string `json:"steps"`
		}{o.DryRun, append([]string{}, steps...)})
		return c.write(printRaw(c.stdout, b))
	}
	last := fmt.Sprintf("sealab %s is set up. A first task:\n  sealab realm new first --bind /sys/service --image sealab\n  sealab task run --realm first sealab -- service list\n", h.Build.Version)
	if o.DryRun {
		last = "dry run: nothing changed\n"
	}
	_, err = io.WriteString(c.stdout, last)
	return c.write(errors.Join(written, err))
}

func hostUninstall(c *client, a *args) error {
	if err := c.cmd.noArgs(a, ""); err != nil {
		return err
	}
	dry := a.bools["dry-run"]
	steps := []string{}
	var written error
	h, err := theHost(c.getenv, func(s string) {
		steps = append(steps, s)
		if !c.json {
			_, err := fmt.Fprintln(c.stdout, printable.Line(s))
			written = errors.Join(written, err)
		}
	})
	if err != nil {
		return err
	}
	left, err := h.Uninstall(c.ctx, dry)
	if err != nil {
		return c.installError("uninstall", err)
	}
	if c.json {
		b, _ := json.Marshal(struct {
			DryRun bool     `json:"dry_run"`
			Steps  []string `json:"steps"`
			Left   []string `json:"left"`
		}{dry, steps, left})
		return c.write(printRaw(c.stdout, b))
	}
	var b strings.Builder
	if dry {
		b.WriteString("dry run: nothing changed\n")
	}
	b.WriteString("This command leaves:\n")
	for _, l := range left {
		fmt.Fprintf(&b, "- %s\n", printable.Line(l))
	}
	_, err = io.WriteString(c.stdout, b.String())
	return c.write(errors.Join(written, err))
}

// installError is the error of "host VERB". In text, each problem of a
// refusal has lines of its own, and the lines of its difference stand below it.
func (c *client) installError(verb string, err error) error {
	var r *install.Refusal
	if !errors.As(err, &r) || c.json {
		return failf("unavailable", "%v", err)
	}
	fmt.Fprintf(c.stderr, "sealab: host %s: the checks failed, and nothing changed:\n", verb)
	for _, problem := range r.Problems {
		mark := "- "
		for _, line := range strings.Split(problem, "\n") {
			fmt.Fprintf(c.stderr, "%s%s\n", mark, printable.Line(line))
			mark = "  "
		}
	}
	return &exitError{code: 1}
}

// hostLinker asks the Linker on the socket of the host.
type hostLinker struct{ socket string }

func (l hostLinker) call(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	answer, err := doContext(ctx, askVersionWait, l.socket, http.MethodPost, path, body)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(answer, out)
}

func (l hostLinker) Version(ctx context.Context) (version.Build, error) {
	var b version.Build
	return b, l.call(ctx, "/sys/version/Get", struct{}{}, &b)
}

func (l hostLinker) Word(ctx context.Context, word string) (string, error) {
	var out struct {
		Images []struct{ Image, Source string }
	}
	if err := l.call(ctx, "/sys/realm/Show", struct{}{}, &out); err != nil {
		return "", err
	}
	for _, i := range out.Images {
		if i.Image == word {
			return i.Source, nil
		}
	}
	return "", nil
}

func (l hostLinker) Bind(ctx context.Context, word, image string) error {
	return l.call(ctx, "/sys/realm/Bind", map[string]any{"images": map[string]string{word: image}}, nil)
}

func (l hostLinker) Realms(ctx context.Context) (map[string]string, error) {
	var out struct{ Realms []struct{ ID, Name string } }
	if err := l.call(ctx, "/sys/realm/List", struct{}{}, &out); err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, r := range out.Realms {
		names[r.ID] = r.Name
	}
	return names, nil
}
