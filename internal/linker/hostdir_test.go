package linker

import (
	"os"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// On the host, New with a directory gives it to the Runner in the root's
// scope, and New, Show and List say which volume is made of which directory.
// Any other volume has none.
func TestTheHostMakesAVolumeOfADirectoryAndReadsItBack(t *testing.T) {
	fr := volumeRunner("other")
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	if got := volumeOf(t, root, "New", `{"name":"team.keys","directory":"/srv/keys"}`); got.Directory != "/srv/keys" {
		t.Errorf("New gave %+v", got)
	}
	if !slices.Contains(fr.callLog(), "MakeVolume / team.keys of /srv/keys") {
		t.Errorf("the Runner was called %q", fr.callLog())
	}
	if got := volumeOf(t, root, "Show", `{"name":"team.keys"}`); got.Directory != "/srv/keys" {
		t.Errorf("Show gave %+v", got)
	}
	list := listOf(t, root)
	if len(list) != 2 || list[0].Directory != "" || list[1].Directory != "/srv/keys" {
		t.Errorf("List gave %+v", list)
	}
}

// The host gives a directory to a volume that a realm owns, at any depth. The
// Runner gets it, the host alone reads it back, a task of the owner does not,
// and the owner lends the volume as any other that it owns.
func TestTheHostGivesADirectoryToAVolumeThatARealmOwns(t *testing.T) {
	fr := volumeRunner()
	l, dir := newTestLinker(t, fr, nil)
	host, dev, _, _ := tree(t, fr, l, dir)
	got := volumeOf(t, host, "New", `{"name":"team.keys","realm":"dev","directory":"/operator/keys"}`)
	if got.Directory != "/operator/keys" || got.Owner != "dev" {
		t.Errorf("New gave %+v", got)
	}
	call := "MakeVolume /" + realmIDOf(t, l, "dev") + " team.keys of /operator/keys"
	if !slices.Contains(fr.callLog(), call) {
		t.Errorf("the Runner was called %q, want %q", fr.callLog(), call)
	}
	if got := volumeOf(t, host, "Show", `{"name":"team.keys","realm":"dev"}`); got.Directory != "/operator/keys" {
		t.Errorf("Show gave %+v", got)
	}
	for _, body := range []string{`{}`, `{"realm":"dev"}`} {
		if a := mustCall(t, host, "POST", volumeSvc+"/List", body); !strings.Contains(string(a.body), `"directory":"/operator/keys"`) {
			t.Errorf("List %s gave %s", body, a.body)
		}
	}
	for _, c := range [][2]string{{"/Show", `{"name":"team.keys"}`}, {"/List", `{}`}} {
		if a := mustCall(t, dev, "POST", volumeSvc+c[0], c[1]); a.status != 200 || strings.Contains(string(a.body), "operator/") {
			t.Errorf("%s of a task answers %d %s", c[0], a.status, a.body)
		}
	}
	newNamed(t, host, `{"name":"dev/low","volumes":["team.keys/a:k:ro"]}`)
	if got := volumeOf(t, host, "Show", `{"name":"team.keys","realm":"dev"}`); len(got.Realms) != 1 || got.Realms[0].Part != "a" {
		t.Errorf("Show gave %+v", got)
	}
}

// Only the host gives a directory. A task that holds sealab.volume and
// sealab.realm, at any depth, for its own realm or for one that it made, gets
// invalid_argument, also with an empty directory, and before the realm is
// looked for. No call of the Runner and no record comes of it.
func TestNewWithADirectoryIsRefusedToATask(t *testing.T) {
	fr := volumeRunner()
	l, dir := newTestLinker(t, fr, nil)
	_, dev, _, sub := tree(t, fr, l, dir)
	owned := readRecordMap(t, l, realmIDOf(t, l, "dev"))["owned"]
	before := len(fr.callLog())
	for name, c := range map[string]struct {
		from caller
		body string
	}{
		"a task":                           {dev, `{"name":"keys","directory":"/srv/keys"}`},
		"a task, for a realm below":        {dev, `{"name":"keys","realm":"sub","directory":"/srv/keys"}`},
		"a task two levels down":           {sub, `{"name":"keys","directory":"/srv/keys"}`},
		"a task, an empty directory":       {dev, `{"name":"keys","directory":""}`},
		"a task, for a realm that is none": {dev, `{"name":"keys","realm":"nothing","directory":"/srv/keys"}`},
	} {
		a := mustCall(t, c.from, "POST", volumeSvc+"/New", c.body)
		if a.status != 400 || !strings.Contains(string(a.body), service.InvalidArgument) || !strings.Contains(string(a.body), "only the host") {
			t.Errorf("%s: answer %d %s", name, a.status, a.body)
		}
	}
	if calls := fr.callLog()[before:]; len(calls) != 0 {
		t.Errorf("the Linker called the Runner: %q", calls)
	}
	if got := readRecordMap(t, l, realmIDOf(t, l, "dev"))["owned"]; len(got.([]any)) != len(owned.([]any)) {
		t.Errorf("the record holds the volumes %v, want %v", got, owned)
	}
}

// No answer to a task gives the directory of a volume that its realm holds,
// also when the task asks for the volume by the host's name for it.
func TestNoAnswerToATaskGivesTheDirectoryOfAVolume(t *testing.T) {
	fr := volumeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	volumeOf(t, root, "New", `{"name":"team.keys","directory":"/operator/keys"}`)
	_, task := ownerRealm(t, l, dir, `["team.keys:keys:ro"]`)
	newBelow(t, task, `{"name":"sub","volumes":["keys/a:k"]}`)
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/", ""},
		{"POST", realmSvc + "/Show", `{}`},
		{"POST", realmSvc + "/Show", `{"realm":"sub"}`},
		{"POST", realmSvc + "/List", `{}`},
		{"POST", volumeSvc + "/List", `{}`},
		{"POST", volumeSvc + "/Show", `{"name":"team.keys"}`},
		{"POST", volumeSvc + "/Show", `{"name":"keys"}`},
		{"POST", volumeSvc + "/Remove", `{"name":"team.keys"}`},
		{"POST", volumeSvc + "/New", `{"name":"keys"}`},
		{"POST", realmSvc + "/New", `{"name":"x","volumes":["team.keys:k"]}`},
	} {
		if a := mustCall(t, task, c.method, c.path, c.body); strings.Contains(string(a.body), "operator/") {
			t.Errorf("%s %s answers %s", c.path, c.body, a.body)
		}
	}
}

// earlierRecord is the record of a realm that holds a volume of the host and
// a part of it, as a Linker that knew no directory of a volume wrote it.
const earlierRecord = `{"id":"k3v9x2ma","parent":"root","name":"dev","services":{"sealab.task":"sealab.task"},"volumes":[{"source":"team.keys","name":"keys","mode":"ro"},{"source":"team.keys/a","name":"part","mode":"rw"}],"images":{"img":"localhost/img"},"memory_max":2147483648,"processes_max":512,"no_run":true}`

// A record of an earlier Linker restores with a volume that the host has made
// of a directory since: the record holds the volume's name alone.
func TestAnEarlierRecordRestoresWithAVolumeOfADirectory(t *testing.T) {
	fr := volumeRunner("team.keys")
	fr.directories = map[string]string{"team.keys": "/srv/keys"}
	l, _ := newTestLinker(t, fr, nil)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordFile(l, "k3v9x2ma"), []byte(earlierRecord), 0o600); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	root := rootCaller(l2)
	spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	wantVolumes(t, "the task's volumes after the restore", fr.started()[0].Volumes, []runner.Volume{
		{Name: "team.keys", Path: "/vol/keys", Mode: "ro"},
		{Name: "team.keys", Path: "/vol/part", Mode: "rw", Part: "a"},
	})
	if got := volumeOf(t, root, "Show", `{"name":"team.keys"}`); got.Directory != "/srv/keys" || len(got.Realms) != 2 {
		t.Errorf("Show gave %+v", got)
	}
}
