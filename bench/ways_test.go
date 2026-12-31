package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The memory of an idle container counts no client of podman, as that of a
// task counts none. The end of the container does not wait for its sleep. The
// containers of the start and memory rows have no network, as a task has none,
// and a worker reaches the server.
// Stand-ins take the place of podman and systemd.
func TestTheIdleContainerOfPodmanHasNoClientAndEndsAtOnce(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	for name, script := range map[string]string{
		"podman": `echo "podman $*" >>"$LOG"
case "$*" in
"volume exists"*) exit 1 ;;
*--interactive*) cat >/dev/null ;;
*"sleep 60") sleep 4; echo started >>"$LOG" ;;
esac`,
		"systemd-run": `while [ "$1" != -- ]; do shift; done; shift; exec "$@"`,
		"systemctl": `echo "systemctl $*" >>"$LOG"
case "$*" in *show*) echo "$CGROUP" ;; esac`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.stat"), []byte("anon 3\nfile 100\nfile_mapped 4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LOG", log)
	// The stand-in names a folder of the test from the root of the cgroups.
	t.Setenv("CGROUP", "../../.."+dir)
	b := &bench{options: options{realm: "r", cpus: 1}, ctx: context.Background(), report: report{CPUs: []int{0}, Skipped: map[string]string{}}}
	b.podmanWay("image", "1", t.TempDir())
	if len(b.ways) != 1 {
		t.Fatalf("no way: %v", b.report.Skipped)
	}
	if args := b.ways[0].start(context.Background()).Args; !slices.Contains(args, "--network=none") || strings.Contains(strings.Join(args, " "), "pasta") {
		t.Errorf("the start row has a network: %q", args)
	}
	if args := b.ways[0].command(context.Background(), false, "true").Args; !slices.Contains(args, "--network=pasta:-T,1") {
		t.Errorf("a worker does not reach the server: %q", args)
	}
	got, err := b.ways[0].memory(context.Background())
	if err != nil || got != 7 {
		t.Fatalf("memory %v, %v", got, err)
	}
	content, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(content), "\n")
	index := func(parts ...string) int {
		return slices.IndexFunc(lines, func(line string) bool {
			return !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(line, p) })
		})
	}
	if index("podman run", "--detach", "sleep 60") < 0 {
		t.Errorf("podman run stays as a client of the container:\n%s", content)
	}
	if started, read := index("started"), index("systemctl", "show"); started > read {
		t.Errorf("the memory is read before podman returns:\n%s", content)
	}
	if i := index("podman run", "sleep 60"); i < 0 || !strings.Contains(lines[i], "--network=none") || strings.Contains(lines[i], "pasta") {
		t.Errorf("the idle container has a network:\n%s", content)
	}
	remove, stop := index("podman rm --force", "--time=0", "label=sealab-bench=r"), index("systemctl --user stop")
	if remove < 0 || remove > stop {
		t.Errorf("the scope stops while the sleep runs:\n%s", content)
	}
}

// standIns puts a shell script of each name on PATH, alone, and returns the
// file that each script can write as $LOG.
func standIns(t *testing.T, scripts map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(dir, "log")
	t.Setenv("PATH", dir)
	t.Setenv("LOG", log)
	return log
}

// The run removes no realm and no volume that it did not make. Only not_found
// says that there is none: with each other answer of "show", the run ends.
func TestOnlyNotFoundSaysThatThereIsNone(t *testing.T) {
	const (
		there   = "exit 0"
		unknown = "echo 'sealab: unavailable: busy' >&2; exit 1"
		none    = "echo 'sealab: not_found: none' >&2; exit 1"
	)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	setUp := func(b *bench) error { return b.setUp() }
	host := func(b *bench) error {
		image := "image"
		_, _, _, err := b.host(t.TempDir(), "r", &image)
		return err
	}
	for _, c := range []struct {
		thing, name, show, want string
		check                   func(*bench) error
		removes                 bool
	}{
		{"realm", "there", there, "the realm r exists", setUp, false},
		{"realm", "not known", unknown, "unavailable", setUp, false},
		{"realm", "none", none, "already_exists", setUp, true},
		{"volume", "there", there, "the volume r.work exists", host, false},
		{"volume", "not known", unknown, "unavailable", host, false},
		{"volume", "none", none, "already_exists", host, true},
	} {
		t.Run(c.thing+" "+c.name, func(t *testing.T) {
			// The command new fails, as it does for a thing that is there. The
			// programs that make the inputs of a run do nothing.
			log := standIns(t, map[string]string{
				"sealab": `echo "$*" >>"$LOG"
case "$*" in
"realm show --json") echo '{}' ;;
"` + c.thing + ` show "*) ` + c.show + ` ;;
"` + c.thing + ` new "*) echo 'sealab: already_exists: there' >&2; exit 1 ;;
esac`,
				"podman": "", "go": "", "git": "", "tar": "",
			})
			t.Setenv("TMPDIR", t.TempDir())
			// In a realm, setUp has no host to make ready.
			b := &bench{options: options{realm: "r", volume: "v", src: src}, inRealm: true, ctx: context.Background(), report: report{Skipped: map[string]string{}}}
			err := c.check(b)
			b.clean()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
			content, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(content), c.thing+" remove"); got != c.removes {
				t.Errorf("%s remove: %v, want %v:\n%s", c.thing, got, c.removes, content)
			}
		})
	}
}
