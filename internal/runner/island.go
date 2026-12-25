package runner

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

const (
	// MaxAllowances bounds the allowances of an island, and the paths of one.
	MaxAllowances = 64
	// MaxAllowance bounds the bytes of the text of an allowance.
	MaxAllowance = 1024
)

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
