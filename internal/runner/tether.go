package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

const (
	// MaxRules bounds the rules of the tethers of a task, and of a realm.
	MaxRules = 64
	// MaxRuleText bounds the bytes of one rule. With MaxRules it bounds the
	// text of a tether, which has no bound of its own.
	MaxRuleText = 1024
	// tethersDir is the directory of the files of the tethers, beside the
	// seccomp profile. Its name is no task's id, so no file of a task is in
	// its place and no sweep of the output takes it for one.
	tethersDir = "tethers.d"
	// tetherLock ends the name of the second file that sealab-tether leaves of a
	// task's network.
	tetherLock = ".lock"
	// tetherFiles bounds the open descriptors of the unit that holds a task's
	// network. sealab-tether
	// holds more than one for each connection of the task, so the task's own
	// bound is a quarter of it.
	tetherFiles    = 524288
	containerFiles = tetherFiles / 4
	// tetherHost is the address at which a task with tethers finds sealab-tether's
	// resolver and, under the name host.sealab.internal, its host.
	tetherHost = "10.255.255.1"
)

// tetherStopPost is the program of the shell that runs after every end of the
// network's unit, with podman and the container's name. podman kill succeeds
// only when it found the container running, so no other end gives the line.
const tetherStopPost = `"$1" kill --signal=KILL "$2" >/dev/null 2>&1 && echo "sealab: the network of this task ended ($SERVICE_RESULT), so the task ends" >&2`

// tethersDir is the directory of the files of the tethers, or "" for a
// Runner with no directory for the seccomp profile.
func (r *Runner) tethersDir() string {
	if r.Output == "" && r.Realms == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(r.seccompPath()), tethersDir)
}

// tetherPath is the path of the network namespace of the task id's tethers, on
// the host and in the Runner.
func (r *Runner) tetherPath(id string) string { return filepath.Join(r.tethersDir(), id) }

// tetherOptions are the options of podman for a container with tethers, beside
// its network and those of every task.
func tetherOptions() []string {
	return []string{
		"--dns=" + tetherHost, "--dns-search=.", "--hosts-file=none",
		// Both names, so that an older sealab-tether, which answers the older
		// name alone, serves the new one too.
		"--add-host=host.sealab.internal:" + tetherHost, "--add-host=host.rasta.internal:" + tetherHost,
		// The defaults of the host's containers.conf do not decide these.
		"--pid=private", "--ipc=private", "--userns=host",
		"--ulimit=nofile=" + strconv.Itoa(containerFiles) + ":" + strconv.Itoa(containerFiles),
	}
}

// servedMost bounds the bytes of the text of what a network serves.
const servedMost = 128

// served returns the text of what a network serves as sealab-tether takes it:
// printable ASCII of at most servedMost bytes. The text comes from a user and
// is for a reader alone, so no text stops a start.
func served(text string) string {
	b := []byte(text[:min(len(text), servedMost)])
	for i, c := range b {
		if c < ' ' || c > '~' {
			b[i] = '?'
		}
	}
	return string(b)
}

// tetherForEnv is the variable that says what the network of in serves, or
// nothing. It is a variable and no option: an older sealab-tether refuses an
// option that it does not know, and ignores a variable.
func tetherForEnv(in StartInput) []string {
	if text := served(in.TetherFor); text != "" {
		return []string{"SEALAB_TETHER_FOR=" + text}
	}
	return nil
}

// tetherUnit is the unit that holds the network of in, whose facts go to facts
// and whose reasons go to log.
func (r *Runner) tetherUnit(in StartInput, facts, log *os.File) *TetherUnit {
	argv := []string{r.Podman, "unshare", r.SealabTether, "up"}
	for _, text := range in.Tethers {
		argv = append(argv, "--allow", text)
	}
	return &TetherUnit{
		Env:      tetherForEnv(in),
		Name:     r.names.tether(in.ID),
		Argv:     append(argv, "--facts", "/dev/stdout", "--at", r.tetherPath(in.ID)),
		StopPost: []string{"/bin/sh", "-c", tetherStopPost, "sh", r.Podman, r.names.container(in.ID)},
		Stdout:   facts,
		Stderr:   log,
	}
}

// startFactsLogger starts the logger of the facts of the task id's tethers in
// slice, and returns the end of writing of its pipe, which the caller closes.
func (r *Runner) startFactsLogger(ctx context.Context, id, slice string) (*os.File, error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	err = r.startLogger(ctx, r.names.tetherLogger(id), slice, id, StreamTether, read)
	read.Close()
	if err != nil {
		write.Close()
		return nil, err
	}
	return write, nil
}

// errNoSealabTether refuses what needs sealab-tether on a host that has none.
var errNoSealabTether = service.Errorf(service.Unavailable, `this host has no sealab-tether, so no task starts with tethers: see "Tethers" in docs/reference/install.md`)

// ruleSeparator stands between two rules in the stored form of the text of a
// tether. No rule holds a ";".
const ruleSeparator = "; "

// Rules returns the rules of text, the stored form of the text of a tether.
func Rules(text string) []string { return strings.Split(text, ruleSeparator) }

// JoinRules returns the stored form of the text of a tether with rules.
func JoinRules(rules []string) string { return strings.Join(rules, ruleSeparator) }

// RuleFault says why rule cannot be one rule of a tether, or "" when it can.
// The language of the rules is sealab-tether's: this is what sealab bounds of a rule
// before it reaches a command line. The Linker checks the rules of the root's
// tethers with it.
func RuleFault(rule string) string {
	switch {
	case !strings.HasPrefix(rule, "in ") && !strings.HasPrefix(rule, "out "):
		return "is no rule: it starts with \"in \" or \"out \""
	case strings.ContainsFunc(rule, func(r rune) bool { return r < 0x20 || r > 0x7e }):
		return "is no rule: it holds printable ASCII alone"
	case strings.Contains(rule, ";"):
		return "holds a semicolon: a text here is one rule"
	case strings.Contains(rule, ","):
		return "holds a comma: a semicolon goes between two rules"
	case len(rule) > MaxRuleText:
		return fmt.Sprintf("is no rule: it has at most %d bytes", MaxRuleText)
	}
	return ""
}

// checkTexts refuses a list of rules that sealab's own bounds refuse.
func checkTexts(texts []string) error {
	if len(texts) > MaxRules {
		return service.Errorf(service.InvalidArgument, "a task has at most %d rules", MaxRules)
	}
	for _, text := range texts {
		if why := RuleFault(text); why != "" {
			return service.Errorf(service.InvalidArgument, "%.256q %s", text, why)
		}
	}
	return nil
}

// checkScript runs sealab-tether check, whose path is its first argument, on each of
// the arguments after it. Ask gives no exit status and no standard error, so
// the script prints what the Runner reads: "ok", "missing" when sealab-tether is not
// there, or the status of the first refusal with the place of its text, and
// then what sealab-tether said, on either stream. A text of a caller is an argument
// alone: no word of one is a word of this program.
const checkScript = `program=$1
shift
[ -x "$program" ] || { echo missing; exit 0; }
i=0
for text; do
	said=$("$program" check --allow "$text" 2>&1)
	status=$?
	[ "$status" -eq 0 ] || { printf '%s %s\n%s\n' "$status" "$i" "$said"; exit 0; }
	i=$((i+1))
done
echo ok`

type checkInput struct {
	Tethers []string `json:"tethers" jsonschema:"Rules of tethers, one in each text: at most 64, each at most 1024 bytes of printable ASCII with no comma and no semicolon, that starts with \"in \" or \"out \". An empty list asks only whether the host can check one."`
}

// checkTethers asks sealab-tether, in one unit, whether it takes each text.
func (r *Runner) checkTethers(ctx context.Context, in checkInput) (struct{}, error) {
	if err := checkTexts(in.Tethers); err != nil {
		return struct{}{}, err
	}
	if r.SealabTether == "" {
		return struct{}{}, errNoSealabTether
	}
	argv := append([]string{"/bin/sh", "-c", checkScript, "sh", r.SealabTether}, in.Tethers...)
	out, err := r.Manager.Ask(ctx, r.names.once("check"), argv)
	if err != nil {
		return struct{}{}, fmt.Errorf("the tethers cannot be checked: %w", err)
	}
	first, said, _ := strings.Cut(string(out), "\n")
	switch first {
	case "ok":
		return struct{}{}, nil
	case "missing":
		return struct{}{}, errNoSealabTether
	}
	// Status 2 is sealab-tether's refusal of a text. Any other says nothing of it.
	if place, ok := strings.CutPrefix(first, "2 "); ok {
		if i, err := strconv.Atoi(place); err == nil && i >= 0 && i < len(in.Tethers) {
			return struct{}{}, service.Errorf(service.InvalidArgument, "%.256q is no rule: %.1024s", in.Tethers[i], strings.TrimSpace(said))
		}
	}
	return struct{}{}, fmt.Errorf("the tethers cannot be checked: the unit answered %.256q", out)
}
