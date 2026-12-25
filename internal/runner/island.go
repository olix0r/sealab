package runner

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

const (
	// MaxAllowances bounds the allowances of an island, and the paths of one.
	MaxAllowances = 64
	// MaxAllowance bounds the bytes of the text of an allowance.
	MaxAllowance = 1024
	// islandsDir is the directory of the files of the islands, beside the
	// seccomp profile. Its name is no task's id, so no file of a task is in
	// its place and no sweep of the output takes it for one.
	islandsDir = "islands.d"
	// islandLock ends the name of the second file that rasta leaves of an
	// island.
	islandLock = ".lock"
	// islandFiles bounds the open descriptors of the island's unit. rasta
	// holds more than one for each connection of the task, so the task's own
	// bound is a quarter of it.
	islandFiles    = 524288
	containerFiles = islandFiles / 4
	// islandHost is the address at which a task in an island finds rasta's
	// resolver and, under the name host.rasta.internal, its host.
	islandHost = "10.255.255.1"
)

// islandStopPost is the program of the shell that runs after every end of the
// island's unit, with podman and the container's name. podman kill succeeds
// only when it found the container running, so no other end gives the line.
const islandStopPost = `"$1" kill --signal=KILL "$2" >/dev/null 2>&1 && echo "sealab: the island of this task ended ($SERVICE_RESULT), so the task ends" >&2`

// islandsDir is the directory of the files of the islands, or "" for a
// Runner with no directory for the seccomp profile.
func (r *Runner) islandsDir() string {
	if r.Output == "" && r.Realms == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(r.seccompPath()), islandsDir)
}

// islandPath is the path of the network namespace of the task id's island, on
// the host and in the Runner.
func (r *Runner) islandPath(id string) string { return filepath.Join(r.islandsDir(), id) }

// islandOptions are the options of podman for a container in an island, beside
// its network and those of every task.
func islandOptions() []string {
	return []string{
		"--dns=" + islandHost, "--dns-search=.", "--hosts-file=none",
		"--add-host=host.rasta.internal:" + islandHost,
		// The defaults of the host's containers.conf do not decide these.
		"--pid=private", "--ipc=private", "--userns=host",
		"--ulimit=nofile=" + strconv.Itoa(containerFiles) + ":" + strconv.Itoa(containerFiles),
	}
}

// islandUnit is the unit that holds the island of in, whose facts go to facts
// and whose reasons go to log.
func (r *Runner) islandUnit(in StartInput, facts, log *os.File) *IslandUnit {
	argv := []string{r.Podman, "unshare", r.Rasta, "up"}
	for _, text := range in.Island {
		argv = append(argv, "--allow", text)
	}
	return &IslandUnit{
		Name:     r.names.island(in.ID),
		Argv:     append(argv, "--facts", "/dev/stdout", "--at", r.islandPath(in.ID)),
		StopPost: []string{"/bin/sh", "-c", islandStopPost, "sh", r.Podman, r.names.container(in.ID)},
		Stdout:   facts,
		Stderr:   log,
	}
}

// startFactsLogger starts the logger of the facts of the task id's island, and
// returns the end of writing of its pipe, which the caller closes. Its
// identifier has a "-", which no task's id has.
func (r *Runner) startFactsLogger(ctx context.Context, id string) (*os.File, error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	err = r.Manager.StartLogger(ctx, r.names.islandLogger(id), r.names.top(), "island-"+id, r.Cat, read)
	read.Close()
	if err != nil {
		write.Close()
		return nil, err
	}
	return write, nil
}

// errNoRasta refuses what needs rasta on a host that has none.
var errNoRasta = service.Errorf(service.Unavailable, `this host has no rasta, so no task runs in an island: see "Islands" in docs/reference/install.md`)

// AllowanceFault says why text cannot be the text of an allowance, or "" when
// it can. The language of allowances is rasta's: this is what sealab bounds of
// a text before it reaches a command line. The Linker checks the island of the
// root with it.
func AllowanceFault(text string) string {
	switch {
	case !strings.HasPrefix(text, "in ") && !strings.HasPrefix(text, "out "):
		return "is no allowance: its text starts with \"in \" or \"out \""
	case strings.ContainsFunc(text, func(r rune) bool { return r < 0x20 || r > 0x7e }):
		return "is no allowance: its text holds printable ASCII alone"
	case strings.Contains(text, ","):
		return "holds a comma, and one path holds one allowance"
	case len(text) > MaxAllowance:
		return fmt.Sprintf("is no allowance: its text has at most %d bytes", MaxAllowance)
	}
	return ""
}

// checkTexts refuses a list of texts that sealab's own bounds refuse.
func checkTexts(texts []string) error {
	if len(texts) > MaxAllowances {
		return service.Errorf(service.InvalidArgument, "an island has at most %d allowances", MaxAllowances)
	}
	for _, text := range texts {
		if why := AllowanceFault(text); why != "" {
			return service.Errorf(service.InvalidArgument, "%.256q %s", text, why)
		}
	}
	return nil
}

// checkScript runs rasta check, whose path is its first argument, on each of
// the arguments after it. Ask gives no exit status and no standard error, so
// the script prints what the Runner reads: "ok", "missing" when rasta is not
// there, or the status of the first refusal with the place of its text, and
// then what rasta said, on either stream. A text of a caller is an argument
// alone: no word of one is a word of this program.
const checkScript = `rasta=$1
shift
[ -x "$rasta" ] || { echo missing; exit 0; }
i=0
for text; do
	said=$("$rasta" check --allow "$text" 2>&1)
	status=$?
	[ "$status" -eq 0 ] || { printf '%s %s\n%s\n' "$status" "$i" "$said"; exit 0; }
	i=$((i+1))
done
echo ok`

type checkInput struct {
	Allowances []string `json:"allowances" jsonschema:"The texts of allowances, at most 64, each at most 1024 bytes of printable ASCII with no comma, that starts with \"in \" or \"out \". An empty list asks only whether the host can check one."`
}

// checkAllowances asks rasta, in one unit, whether each text is an allowance.
func (r *Runner) checkAllowances(ctx context.Context, in checkInput) (struct{}, error) {
	if err := checkTexts(in.Allowances); err != nil {
		return struct{}{}, err
	}
	if r.Rasta == "" {
		return struct{}{}, errNoRasta
	}
	unit := r.names.baseName() + "-check-" + strings.ToLower(rand.Text()) + serviceSuffix
	argv := append([]string{"/bin/sh", "-c", checkScript, "sh", r.Rasta}, in.Allowances...)
	out, err := r.Manager.Ask(ctx, unit, argv)
	if err != nil {
		return struct{}{}, fmt.Errorf("the allowances cannot be checked: %w", err)
	}
	first, said, _ := strings.Cut(string(out), "\n")
	switch first {
	case "ok":
		return struct{}{}, nil
	case "missing":
		return struct{}{}, errNoRasta
	}
	// Status 2 is rasta's refusal of a text. Any other says nothing of it.
	if place, ok := strings.CutPrefix(first, "2 "); ok {
		if i, err := strconv.Atoi(place); err == nil && i >= 0 && i < len(in.Allowances) {
			return struct{}{}, service.Errorf(service.InvalidArgument, "%.256q is no allowance: %.1024s", in.Allowances[i], strings.TrimSpace(said))
		}
	}
	return struct{}{}, fmt.Errorf("the allowances cannot be checked: the unit answered %.256q", out)
}
