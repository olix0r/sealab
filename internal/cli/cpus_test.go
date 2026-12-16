package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

// --cpus N sends cpu_max in thousandths of one core, and the head of the
// realm prints the exact decimal back.
func TestCPUsMapsToCPUMaxAndPrintsAsCores(t *testing.T) {
	h := newTestHost(t)
	for i, c := range []struct {
		value string
		max   uint64
		shown string
	}{{"4", 4000, "4"}, {"0.5", 500, "0.5"}, {"0.125", 125, "0.125"}, {"0.01", 10, "0.01"}, {"1.050", 1050, "1.05"}} {
		name := "r" + string(rune('a'+i))
		out := h.must(t, "realm", "new", name, "--cpus", c.value, "--image", "runs=localhost/runs:dev", "--json")
		var got struct {
			CPUMax uint64 `json:"cpu_max"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil || got.CPUMax != c.max {
			t.Errorf("--cpus %s sent cpu_max %d (%v), want %d", c.value, got.CPUMax, err, c.max)
		}
		wantLines(t, "realm show "+name, h.must(t, "realm", "show", name), `limits  memory 2G, processes 512, cpus `+strings.ReplaceAll(c.shown, ".", `\.`))
	}
}

func TestCPUsRefusesWhatIsNoNumberOfCoresAtLeastAHundredth(t *testing.T) {
	for _, v := range []string{"0", "0.0", "0.009", ".5", "1.2345", "-1", "x", "", "18446744073709551615"} {
		args := []string{"realm", "new", "a", "--cpus=" + v}
		code, out, errb := run(args...)
		wantRefusal(t, strings.Join(args, " "), code, out, errb, 2,
			`invalid_argument: --cpus "`+v+`" is not a number of cores such as 4 or 0.5, at least 0.01`, "  sealab realm new [options] NAME\n")
	}
}

func TestTheGuideAndTheHelpNameCPUs(t *testing.T) {
	for _, topic := range []string{"realm", "team"} {
		if _, text, _ := run("skill", topic); !strings.Contains(text, "--cpus") {
			t.Errorf("the topic %s does not name --cpus", topic)
		}
	}
	if _, out, _ := run("realm", "new", "--help"); !strings.Contains(out, "  --cpus N ") {
		t.Errorf("the help of realm new has no row for --cpus:\n%s", out)
	}
}
