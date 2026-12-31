package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// label marks each container of podman that the run starts.
const label = "sealab-bench"

// host makes what a run on a host needs in the root and in podman: the image
// and its word, a volume, and a tether to the server of the network rows. It
// returns the volume, the tether or "", and the port of the server.
func (b *bench) host(work, part string, image *string) (volume, tether, port string, err error) {
	if _, err := exec.LookPath("podman"); err != nil {
		return "", "", "", fmt.Errorf("the run needs podman for its image: %w", err)
	}
	out, err := stdout(execute(b.ctx, "sealab", "realm", "show", "--json"))
	if err != nil {
		return "", "", "", err
	}
	var root struct {
		Images  []struct{ Image string } `json:"images"`
		Tethers []struct{ Name string }  `json:"tethers"`
	}
	if err := json.Unmarshal(out, &root); err != nil {
		return "", "", "", fmt.Errorf("sealab realm show --json: %w", err)
	}
	for _, i := range root.Images {
		if i.Image == b.realm {
			return "", "", "", fmt.Errorf("the root has the image word %s: give another --realm", b.realm)
		}
	}
	path := "/" + part + "/host"
	for _, t := range root.Tethers {
		if t.Name == path {
			return "", "", "", fmt.Errorf("the root has the tether %s: give another --realm", path)
		}
	}
	volume = part + ".work"
	if _, err := stdout(execute(b.ctx, "sealab", "volume", "show", volume)); err == nil {
		return "", "", "", fmt.Errorf("the volume %s exists: give another --realm", volume)
	} else if !notFound(err) {
		return "", "", "", err
	}

	if *image == "" {
		*image = "localhost/sealab-bench:" + b.realm
		if err := b.do("podman", "image", "exists", *image); err == nil {
			return "", "", "", fmt.Errorf("the image %s exists: remove it, or give another --realm", *image)
		}
		// The context of the build is a folder that holds this file alone.
		file := filepath.Join(work, "image", "Containerfile")
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return "", "", "", err
		}
		from := "FROM docker.io/library/golang:" + strings.TrimPrefix(strings.Fields(runtime.Version())[0], "go") + "\n"
		if err := os.WriteFile(file, []byte(from), 0o644); err != nil {
			return "", "", "", err
		}
		say("building %s", *image)
		b.made("podman", "rmi", "--ignore", *image)
		if err := b.do("podman", "build", "-t", *image, "-f", file, filepath.Dir(file)); err != nil {
			return "", "", "", err
		}
	}
	if port, err = b.listen(); err != nil {
		return "", "", "", err
	}
	b.made("sealab", "realm", "unbind", "--image", b.realm)
	if err := b.sealab("realm", "bind", "--image", b.realm+"="+*image); err != nil {
		return "", "", "", err
	}
	b.made("sealab", "volume", "remove", volume)
	if err := b.sealab("volume", "new", volume); err != nil {
		return "", "", "", err
	}
	// A host with no sealab-tether refuses the tether, and then its two ways
	// say why.
	if err := b.sealab("realm", "bind", "--tether", path+"=out tcp to host:"+port); err != nil {
		b.report.Skipped["task+tether"] = err.Error()
		b.report.Skipped["sandbox+tether"] = err.Error()
		return volume, "", port, nil
	}
	b.made("sealab", "realm", "unbind", "--tether", path)
	return volume, path, port, nil
}

// scoped runs args in a scope of systemd with the bounds of a way, when the
// host gives one.
func (b *bench) scoped(unit string, args []string) []string {
	scope := []string{"systemd-run", "--user", "--scope", "--quiet", "--collect"}
	if unit != "" {
		scope = append(scope, "--unit="+unit)
	}
	scope = append(scope,
		"-p", "Delegate=yes",
		"-p", "CPUQuota="+strconv.Itoa(100*b.cpus)+"%",
		"-p", "AllowedCPUs="+b.cpuArg(),
		"-p", "MemoryMax="+memory, "--")
	return append(scope, args...)
}

// scopes says whether the host makes a scope with the bounds.
func (b *bench) scopes() bool {
	argv := b.scoped("", []string{"true"})
	return b.do(argv[0], argv[1:]...) == nil
}

// idle starts argv, which runs a sleep in a scope of the name unit, and reads
// the memory of the scope as the Runner reads that of a task. With end, argv
// returns when the sleep runs, and end stops the sleep: a sleep that is pid 1
// of a container ignores the SIGTERM of the scope's stop.
func idle(ctx context.Context, unit string, argv, end []string) (float64, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := execute(ctx, argv[0], argv[1:]...)
	wait := cmd.Wait
	defer func() {
		if end != nil {
			stdout(execute(context.Background(), end[0], end[1:]...))
		}
		stdout(execute(context.Background(), "systemctl", "--user", "stop", unit))
		cancel()
		wait()
	}()
	if end == nil {
		if err := cmd.Start(); err != nil {
			return 0, err
		}
	} else {
		wait = func() error { return nil }
		if _, err := stdout(cmd); err != nil {
			return 0, err
		}
	}
	time.Sleep(3 * time.Second)
	out, err := stdout(execute(ctx, "systemctl", "--user", "show", unit, "-p", "ControlGroup", "--value"))
	if err != nil {
		return 0, err
	}
	stat, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", strings.TrimSpace(string(out)), "memory.stat"))
	if err != nil {
		return 0, err
	}
	var sum float64
	found := 0
	for line := range strings.Lines(string(stat)) {
		name, count, _ := strings.Cut(strings.TrimSpace(line), " ")
		if name != "anon" && name != "file_mapped" {
			continue
		}
		n, err := strconv.ParseFloat(count, 64)
		if err != nil {
			return 0, err
		}
		sum, found = sum+n, found+1
	}
	if found != 2 {
		return 0, errors.New("the scope has no count of memory")
	}
	return sum, nil
}

func (b *bench) bareWay(work, port, socket string) {
	scopes := b.scopes()
	if !scopes {
		b.report.Notes = append(b.report.Notes, "no scope of systemd: bare and podman are pinned to the processors and have no bound of memory")
	}
	w := &way{
		name:   "bare",
		inputs: filepath.Join(work, "in"),
		dir:    filepath.Join(work, "bare"),
		// A task's /tmp is memory, and the host's /tmp can be a disk.
		tmp:  filepath.Join("/dev/shm", filepath.Base(work)),
		addr: "127.0.0.1:" + port,
		call: "unix:" + socket,
	}
	b.removals = append(b.removals, func(context.Context) error { return os.RemoveAll(w.tmp) })
	w.command = func(ctx context.Context, stdin bool, args ...string) *exec.Cmd {
		if scopes {
			args = b.scoped("", args)
		}
		return execute(ctx, args[0], args[1:]...)
	}
	w.start = func(ctx context.Context) *exec.Cmd { return execute(ctx, "true") }
	w.memory = func(ctx context.Context) (float64, error) {
		unit := "sealab-bench-" + b.realm + "-bare.scope"
		return idle(ctx, unit, b.scoped(unit, []string{"sleep", "60"}), nil)
	}
	b.add(w)
}

func (b *bench) podmanWay(image, port, inputs string) {
	volume := label + "-" + b.realm
	if b.do("podman", "volume", "exists", volume) == nil {
		b.report.Skipped["podman"] = "the podman volume " + volume + " exists"
		return
	}
	b.made("podman", "volume", "rm", "--force", volume)
	remove := []string{"podman", "rm", "--force", "--ignore", "--filter", "label=" + label + "=" + b.realm}
	b.made(remove[0], remove[1:]...)
	if err := b.do("podman", "volume", "create", volume); err != nil {
		b.report.Skipped["podman"] = err.Error()
		return
	}
	scopes := b.scopes()
	// The bounds and the root of a task.
	run := func(network string, extra ...string) []string {
		args := []string{"podman", "run", "--rm", "--runtime=crun", "--pull=never", "--read-only",
			"--label=" + label + "=" + b.realm, "--network=" + network, "--volume=" + volume + ":" + mount}
		return append(args, extra...)
	}
	w := &way{name: "podman", inputs: mount + "/in", dir: mount + "/podman", tmp: "/tmp/bench", addr: "127.0.0.1:" + port}
	w.command = func(ctx context.Context, stdin bool, args ...string) *exec.Cmd {
		var extra []string
		if scopes {
			// The container stays in the cgroup of the scope.
			extra = append(extra, "--cgroups=split")
		}
		if stdin {
			extra = append(extra, "--interactive")
		}
		// The network that podman gives a rootless container, which here also
		// leads to the server.
		argv := run("pasta:-T,"+port, append(append(extra, image), args...)...)
		if scopes {
			argv = b.scoped("", argv)
		}
		return execute(ctx, argv[0], argv[1:]...)
	}
	w.start = func(ctx context.Context) *exec.Cmd {
		// A task with no tether has no network, so the start and memory rows
		// count no pasta.
		argv := run("none", image, "true")
		return execute(ctx, argv[0], argv[1:]...)
	}
	w.memory = func(ctx context.Context) (float64, error) {
		unit := "sealab-bench-" + b.realm + "-podman.scope"
		// Detached, as the unit of a task runs podman, so that the scope holds
		// no client of podman.
		argv := b.scoped(unit, run("none", "--detach", "--cgroups=split", image, "sleep", "60"))
		return idle(ctx, unit, argv, append(slices.Clone(remove), "--time=0"))
	}
	if err := b.fill(w, inputs); err != nil {
		b.report.Skipped["podman"] = err.Error()
		return
	}
	b.add(w)
}

// task is a way that runs each thing in a task of realm.
func (b *bench) task(realm, image string) *way {
	w := &way{}
	w.command = func(ctx context.Context, stdin bool, args ...string) *exec.Cmd {
		argv := []string{"task", "run", "--realm", realm}
		if stdin {
			argv = append(argv, "--stdin")
		}
		return execute(ctx, "sealab", slices.Concat(argv, []string{image, "--"}, args)...)
	}
	w.start = func(ctx context.Context) *exec.Cmd { return w.command(ctx, false, "true") }
	w.memory = func(ctx context.Context) (float64, error) {
		out, err := stdout(execute(ctx, "sealab", "task", "run", "--detach", "--realm", realm, image, "--", "sleep", "60"))
		if err != nil {
			return 0, err
		}
		id := strings.TrimSpace(string(out))
		defer stdout(execute(context.Background(), "sealab", "task", "stop", "--realm", realm, id))
		time.Sleep(3 * time.Second)
		out, err = stdout(execute(ctx, "sealab", "task", "show", "--json", "--realm", realm, id))
		if err != nil {
			return 0, err
		}
		var task struct {
			Memory *float64 `json:"memory_bytes"`
		}
		if err := json.Unmarshal(out, &task); err != nil {
			return 0, err
		}
		if task.Memory == nil {
			return 0, errors.New("the host gives no memory of a task")
		}
		return *task.Memory, nil
	}
	return w
}
