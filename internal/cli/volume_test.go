package cli

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// A maker gives a realm volumes with --volume SOURCE:NAME[:ro] at new and at
// bind. realm show lists them apart from the names, each with its name and
// where a task has it, and volume list on the host says which volumes the
// host offers. The word sealab.volume is no source.
func TestAVolumeIsGivenWithVolumeAndShownApart(t *testing.T) {
	h := newTestHost(t)
	h.runner.volumes = []string{"team.src"}
	wantAbsent(t, "service list on the host", h.must(t, "service", "list"), "VOLUME", "team.src")
	wantLines(t, "volume list on the host", h.must(t, "volume", "list"), `(?m)^team\.src +- +-$`)
	out := h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--volume", "team.src:src:ro", "--bind", "/sealab.task", "--image", "runs")
	wantLines(t, "realm new", out, `(?m)^VOLUME +PATH +MODE +SOURCE$`, `(?m)^src +/vol/src +ro +team\.src$`)
	wantLines(t, "realm bind", h.must(t, "realm", "bind", "dev", "--volume", "team.src:other"), `(?m)^other +/vol/other +rw +team\.src$`, `(?m)^src +/vol/src +ro +team\.src$`)
	code, out, errb := h.sealab("realm", "bind", "dev", "--volume", "team.gone:other")
	wantRefusal(t, "a volume of no source at bind", code, out, errb, 1, `not_found: the host offers no volume "team.gone", the source of the volume "other"`, "")
	h.must(t, "realm", "new", "maker", "--bind", "/sys/service", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--image", "runs")
	code, out, errb = h.in(h.task(t, "maker"), "realm", "new", "sub", "--volume", "sealab.volume:scratch", "--image", "runs")
	wantRefusal(t, "the source sealab.volume from a task", code, out, errb, 1,
		`not_found: the realm above holds and owns no volume "sealab.volume", the source of the volume "scratch"`, "")
	id := h.task(t, "dev")
	_, out, _ = h.in(id, "realm", "show")
	wantLines(t, "realm show inside", out, `(?m)^VOLUME +PATH +MODE$`, `(?m)^src +/vol/src +ro$`)
	for _, bad := range []string{"team.src", "team.src:w:rx", "team.src:/work"} {
		if code, _, errb := h.sealab("realm", "new", "x", "--volume", bad); code == 0 || errb == "" {
			t.Errorf("--volume %s: exit %d, %q", bad, code, errb)
		}
	}
}

// volume new, show, list and remove print by the rules of the output notes:
// a table with a header row, a line and a table for one volume, and one line
// for a removal. --json prints the answer as it came.
func TestVolumeVerbsOnTheHost(t *testing.T) {
	h := newTestHost(t)
	h.runner.volumes = []string{"team.cache"}
	if out := h.must(t, "volume", "new", "team.src"); out != "volume team.src\n\nREALM  NAME  MODE  PART\n" {
		t.Errorf("volume new:\n%s", out)
	}
	h.must(t, "realm", "new", "dev", "--volume", "team.src/ws:work:ro", "--image", "runs")
	h.must(t, "realm", "new", "qa", "--volume", "team.src:src", "--image", "runs")
	if out, want := h.must(t, "volume", "list"), "VOLUME      OWNER  REALMS\nteam.cache  -      -\nteam.src    -      dev,qa\n"; out != want {
		t.Errorf("volume list:\n%s\nwant:\n%s", out, want)
	}
	if out, want := h.must(t, "volume", "show", "team.src"), "volume team.src\n\nREALM  NAME  MODE  PART\ndev    work  ro    ws\nqa     src   rw    -\n"; out != want {
		t.Errorf("volume show:\n%s\nwant:\n%s", out, want)
	}
	code, out, errb := h.sealab("volume", "remove", "team.src")
	wantRefusal(t, "volume remove of a held volume", code, out, errb, 1, "invalid_argument: the realms dev, qa hold the volume team.src", "")
	if out := h.must(t, "volume", "remove", "team.cache"); out != "volume team.cache removed\n" {
		t.Errorf("volume remove: %q", out)
	}
	if out, want := h.must(t, "volume", "list"), "VOLUME    OWNER  REALMS\nteam.src  -      dev,qa\n"; out != want {
		t.Errorf("volume list after the removal:\n%s\nwant:\n%s", out, want)
	}
	for _, args := range [][]string{{"volume", "show", "team.src", "--json"}, {"volume", "list", "--json"}, {"volume", "remove", "team.none", "--json"}} {
		_, out, errb := h.sealab(args...)
		if !strings.Contains(out+errb, `"`) {
			t.Errorf("%v --json: stdout %q stderr %q", args, out, errb)
		}
	}
	h.runner.volumes = nil
	if out := h.must(t, "volume", "list"); out != "VOLUME  OWNER  REALMS\n" {
		t.Errorf("an empty volume list: %q", out)
	}
	if out := h.must(t, "volume", "list", "--json"); out != "{\"volumes\":[]}\n" {
		t.Errorf("an empty volume list --json: %q", out)
	}
}

// volume new --realm makes a volume that a realm owns, and prints its owner.
func TestVolumeNewTakesARealm(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--bind", "/sealab.volume", "--image", "runs")
	if out, want := h.must(t, "volume", "new", "scratch", "--realm", "dev"), "volume scratch\nowner dev\n\nREALM  NAME  MODE  PART\n"; out != want {
		t.Errorf("volume new --realm dev:\n%s\nwant:\n%s", out, want)
	}
	if out, want := h.must(t, "volume", "list", "--realm", "dev"), "VOLUME   OWNER  REALMS\nscratch  dev    -\n"; out != want {
		t.Errorf("volume list --realm dev:\n%s\nwant:\n%s", out, want)
	}
	code, out, errb := h.sealab("volume", "new", "x", "--realm", "nothing")
	wantRefusal(t, "volume new of a realm that the caller did not make", code, out, errb, 1, "not_found: realm nothing not found", "")
}

// Each verb of volume refuses a wrong count of arguments.
func TestVolumeVerbsRefuseAWrongCountOfNames(t *testing.T) {
	h := newTestHost(t)
	for _, args := range [][]string{
		{"volume", "new"}, {"volume", "new", "a", "b"}, {"volume", "list", "a"}, {"volume", "show"}, {"volume", "remove"}, {"volume", "remove", "a", "b"},
	} {
		if code, out, errb := h.sealab(args...); code != 2 || out != "" || !strings.Contains(errb, "sealab volume") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
	if code, _, errb := h.sealab("volumes"); code != 2 || !strings.Contains(errb, "the noun is volume") {
		t.Errorf("volumes: exit %d, stderr %q", code, errb)
	}
}

// A task holds no sealab.volume, so each verb says which realm lacks it.
func TestVolumeVerbsInATaskSayThatTheRealmLacksTheService(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sealab.task", "--image", "runs")
	id := h.task(t, "dev")
	for _, args := range [][]string{{"volume", "list"}, {"volume", "new", "x"}, {"volume", "show", "x"}, {"volume", "remove", "x"}} {
		code, out, errb := h.in(id, args...)
		wantRefusal(t, strings.Join(args, " ")+" in a task", code, out, errb, 1, "not_found: realm dev does not hold /sys/volume", "")
	}
}

// In a realm that holds sealab.volume, a task makes, lists, shows and
// removes the volumes that its realm owns, and the host acts on those of a
// realm with --realm. list gives the owner of each volume, named from the
// caller's realm down, and "-" for none. show gives the owner below its head
// when there is one.
func TestVolumeVerbsOnTheVolumesThatARealmOwns(t *testing.T) {
	h := newTestHost(t)
	h.runner.volumes = []string{"team.cache"}
	h.must(t, "realm", "new", "dev", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--bind", "/sealab.volume", "--image", "runs")
	id := h.task(t, "dev")
	if code, out, errb := h.in(id, "volume", "new", "src"); code != 0 || out != "volume src\n\nREALM  NAME  MODE  PART\n" {
		t.Fatalf("volume new in a task: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if _, out, _ := h.in(id, "volume", "list"); out != "VOLUME  OWNER  REALMS\nsrc     -      -\n" {
		t.Errorf("volume list in a task:\n%s", out)
	}
	if _, out, _ := h.in(id, "volume", "show", "src"); out != "volume src\n\nREALM  NAME  MODE  PART\n" {
		t.Errorf("volume show in a task:\n%s", out)
	}
	if out, want := h.must(t, "volume", "list"), "VOLUME      OWNER  REALMS\nteam.cache  -      -\nsrc         dev    -\n"; out != want {
		t.Errorf("volume list on the host:\n%s\nwant:\n%s", out, want)
	}
	if out, want := h.must(t, "volume", "list", "--realm", "dev"), "VOLUME  OWNER  REALMS\nsrc     dev    -\n"; out != want {
		t.Errorf("volume list --realm dev:\n%s\nwant:\n%s", out, want)
	}
	if out, want := h.must(t, "volume", "show", "src", "--realm", "dev"), "volume src\nowner dev\n\nREALM  NAME  MODE  PART\n"; out != want {
		t.Errorf("volume show --realm dev:\n%s\nwant:\n%s", out, want)
	}
	if out := h.must(t, "volume", "show", "src", "--realm", "dev", "--json"); !strings.Contains(out, `"owner":"dev"`) {
		t.Errorf("volume show --json: %s", out)
	}
	code, out, errb := h.sealab("volume", "show", "src")
	wantRefusal(t, "volume show of an owned volume with no realm", code, out, errb, 1, "not_found: the host offers no volume src", "")
	if out := h.must(t, "volume", "remove", "src", "--realm", "dev"); out != "volume src removed\n" {
		t.Errorf("volume remove --realm dev: %q", out)
	}
	if _, out, _ := h.in(id, "volume", "list"); out != "VOLUME  OWNER  REALMS\n" {
		t.Errorf("volume list after the removal:\n%s", out)
	}
}

// A refusal names the realm that the request gave, and a request that gave
// none keeps the short message.
func TestVolumeRefusalsNameTheRealmThatOwnsNothing(t *testing.T) {
	h := newTestHost(t)
	h.runner.volumes = []string{"team.cache"}
	h.must(t, "realm", "new", "dev", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--bind", "/sealab.volume", "--image", "runs")
	for _, verb := range []string{"show", "remove"} {
		code, out, errb := h.sealab("volume", verb, "team.cache", "--realm", "dev")
		wantRefusal(t, "volume "+verb+" of a volume that the realm does not own", code, out, errb, 1,
			"not_found: the realm dev owns no volume team.cache", "")
	}
	id := h.task(t, "dev")
	code, out, errb := h.in(id, "volume", "show", "nosuch")
	wantRefusal(t, "volume show in a task with no realm", code, out, errb, 1, "not_found: the realm owns no volume nosuch", "")
}

// volume new --dir gives the host's directory, as it was written, and volume
// new and show print it. volume list has a column for it only when a volume of
// the list has one. In a task, --dir is the Linker's refusal.
func TestVolumeNewTakesADirectoryOfTheHost(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "volume", "new", "team.src")
	if out, want := h.must(t, "volume", "list"), "VOLUME    OWNER  REALMS\nteam.src  -      -\n"; out != want {
		t.Errorf("volume list with no directory:\n%s\nwant:\n%s", out, want)
	}
	want := "volume team.keys\ndirectory /operator/keys\n\nREALM  NAME  MODE  PART\n"
	if out := h.must(t, "volume", "new", "team.keys", "--dir", "/operator/keys"); out != want {
		t.Errorf("volume new --dir:\n%s\nwant:\n%s", out, want)
	}
	if out := h.must(t, "volume", "show", "team.keys"); out != want {
		t.Errorf("volume show:\n%s\nwant:\n%s", out, want)
	}
	if out, want := h.must(t, "volume", "list"), "VOLUME     OWNER  REALMS  DIRECTORY\nteam.keys  -      -       /operator/keys\nteam.src   -      -       -\n"; out != want {
		t.Errorf("volume list:\n%s\nwant:\n%s", out, want)
	}
	// An empty --dir, as of a shell's variable that is not set, reaches the
	// Runner, which refuses it, and makes no volume of podman's own.
	h.must(t, "volume", "new", "team.unset", "--dir", "")
	if dir, ok := h.runner.directories["team.unset"]; !ok || dir != "" {
		t.Errorf("an empty --dir reached the Runner as %q, %v", dir, ok)
	}
	h.must(t, "realm", "new", "dev", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--bind", "/sealab.volume", "--volume", "team.keys:keys", "--image", "runs")
	id := h.task(t, "dev")
	code, out, errb := h.in(id, "volume", "new", "x", "--dir", "/operator/keys")
	wantRefusal(t, "volume new --dir in a task", code, out, errb, 1, "invalid_argument: only the host gives a volume a directory", "")
	for _, args := range [][]string{{"volume", "list"}, {"realm", "show"}, {"service", "list", "--json"}} {
		if _, out, errb := h.in(id, args...); strings.Contains(out+errb, "operator/") || strings.Contains(out, "DIRECTORY") {
			t.Errorf("%v in a task: %s%s", args, out, errb)
		}
	}
}

// volume new --realm --dir makes a volume of the host's directory that the realm
// owns. The host reads the directory, and a task of the owner does not.
func TestVolumeNewGivesARealmADirectoryOfTheHost(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--bind", "/sealab.volume", "--image", "runs")
	want := "volume keys\nowner dev\ndirectory /operator/keys\n\nREALM  NAME  MODE  PART\n"
	if out := h.must(t, "volume", "new", "keys", "--realm", "dev", "--dir", "/operator/keys"); out != want {
		t.Errorf("volume new --realm --dir:\n%s\nwant:\n%s", out, want)
	}
	if out := h.must(t, "volume", "show", "keys", "--realm", "dev"); out != want {
		t.Errorf("volume show --realm:\n%s\nwant:\n%s", out, want)
	}
	if out, want := h.must(t, "volume", "list"), "VOLUME  OWNER  REALMS  DIRECTORY\nkeys    dev    -       /operator/keys\n"; out != want {
		t.Errorf("volume list:\n%s\nwant:\n%s", out, want)
	}
	h.must(t, "realm", "new", "dev/low", "--volume", "keys:k:ro", "--image", "runs")
	id := h.task(t, "dev")
	for _, args := range [][]string{{"volume", "list"}, {"volume", "show", "keys"}, {"realm", "show"}, {"realm", "show", "low"}} {
		code, out, errb := h.in(id, args...)
		if code != 0 || strings.Contains(out+errb, "operator") || strings.Contains(out, "DIRECTORY") {
			t.Errorf("%v in a task of the owner: %d %s%s", args, code, out, errb)
		}
	}
}

// volume list and volume show mark a holder that the Linker holds.
func TestVolumeVerbsMarkAHeldHolder(t *testing.T) {
	const volume = `{"name":"team.src","realms":[{"realm":"dev","name":"src","mode":"rw"},{"realm":"qa","name":"src","mode":"ro","held":true}]}`
	h := &testHost{root: unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/List") {
			io.WriteString(w, `{"volumes":[`+volume+`]}`)
			return
		}
		io.WriteString(w, volume)
	}))}
	if out, want := h.must(t, "volume", "list"), "VOLUME    OWNER  REALMS\nteam.src  -      dev,qa (held)\n"; out != want {
		t.Errorf("volume list:\n%s\nwant:\n%s", out, want)
	}
	if out, want := h.must(t, "volume", "show", "team.src"), "volume team.src\n\nREALM      NAME  MODE  PART\ndev        src   rw    -\nqa (held)  src   ro    -\n"; out != want {
		t.Errorf("volume show:\n%s\nwant:\n%s", out, want)
	}
}
