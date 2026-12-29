package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

// --live N sends live_max, the head of the realm prints it back, and the
// realm that the caller is in shows the bound that binds it.
func TestLiveMapsToLiveMaxAndPrintsInTheLimits(t *testing.T) {
	h := newTestHost(t)
	out := h.must(t, "realm", "new", "team", "--bind", "/sys/service", "--live", "32", "--bind", "/sealab.task", "--image", "runs", "--json")
	var got struct {
		LiveMax uint64 `json:"live_max"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.LiveMax != 32 {
		t.Errorf("--live 32 sent live_max %d (%v), want 32", got.LiveMax, err)
	}
	wantLines(t, "realm show team", h.must(t, "realm", "show", "team"), `limits  memory 2G, processes 512, cpus -, live 32`)
	wantLines(t, "realm bind --live", h.must(t, "realm", "bind", "team", "--live", "8"), `limits  memory 2G, processes 512, cpus -, live 8`)
	id := h.task(t, "team")
	code, out, errb := h.in(id, "realm", "show")
	if code != 0 {
		t.Fatalf("realm show in the task: exit %d, %s", code, errb)
	}
	wantLines(t, "realm show in the task", out, `limits  memory 2G, processes 512, cpus -, live 8`)
	code, out, errb = h.in(id, "realm", "show", "--json")
	if code != 0 || !strings.Contains(out, `"live_max":8`) {
		t.Errorf("realm show --json in the task: exit %d, %s%s", code, out, errb)
	}
}

func TestLiveRefusesWhatIsNoWholeNumberAboveZero(t *testing.T) {
	for _, v := range []string{"0", "1.5", "-1", "x", ""} {
		args := []string{"realm", "new", "a", "--live=" + v}
		code, out, errb := run(args...)
		wantRefusal(t, strings.Join(args, " "), code, out, errb, 2,
			`invalid_argument: --live "`+v+`" is not a whole number above 0`, "  sealab realm new [options] NAME\n")
	}
}

// The text form has the member live_max: apply makes the realm with it,
// --print writes it, --check reports it, and a text that leaves it out clears
// it.
func TestApplyStatesTheBoundAsTheMemberLiveMax(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	text := func(members string) string {
		return `{` + protocolOf + `,"realms":{"search":{` + members + `}}}`
	}
	w.wantApply(t, "the first apply", text(`"live_max":4`), 0, "realm search: made\n")
	wantLines(t, "realm show", h.must(t, "realm", "show", "blog/search"), `limits  .*, live 4`)
	socket := readOnly(t, h, id, nil)
	if code, out, errb := applyAt(socket, "", "--print"); code != 0 || !strings.Contains(out, `"live_max": 4`) {
		t.Errorf("--print: exit %d, stderr %q, stdout %s", code, errb, out)
	}
	const want = "live_max search: not stated: text -, realm 4\n"
	if code, out, errb := applyAt(socket, text(``), "--check", "-"); code != 3 || out != want {
		t.Errorf("--check: exit %d, stderr %q, stdout %q", code, errb, out)
	}
	w.wantApply(t, "a text without it", text(``), 0, "realm search: changed\n")
	wantLines(t, "realm show", h.must(t, "realm", "show", "blog/search"), `limits  .*, live -`)
}
