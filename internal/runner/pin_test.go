package runner

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

const anotherID = "2222222222222222222222222222222222222222222222222222222222222222"

var boundName = "localhost/sealab-bound:" + imageID

// podmanRuns returns each command of podman that a unit ran to tag or untag.
func podmanRuns(f *fakeManager) []string {
	var out []string
	for _, argv := range f.asks {
		if len(argv) > 1 && (argv[1] == "tag" || argv[1] == "untag") {
			out = append(out, strings.Join(argv[1:], " "))
		}
	}
	return out
}

// started returns the arguments of the unit of the task id.
func startedArgv(t *testing.T, f *fakeManager) []string {
	t.Helper()
	for unit, cmd := range f.started {
		if strings.HasSuffix(unit, serviceSuffix) && slices.Contains(cmd.Argv, "--") {
			return cmd.Argv
		}
	}
	t.Fatal("no task started")
	return nil
}

// A start with the config of its image asks podman nothing about the image, and
// runs the image of the id with that config.
func TestAStartWithTheConfigOfItsImageAsksPodmanNothingAboutIt(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","config":{"name":"localhost/client:dev","id":"`+imageID+`","layers":1,"cmd":["sh"]}}`, &struct{}{})
	for _, q := range f.queries {
		if strings.HasPrefix(q, "/images/") {
			t.Errorf("the service got %q", q)
		}
	}
	argv := startedArgv(t, f)
	if got := argv[slices.Index(argv, "--")+1]; got != imageID {
		t.Errorf("the task runs %s, want the id %s", got, imageID)
	}
	if len(f.imageAsks) != 1 || !slices.Contains(f.imageAsks[0], imageID) {
		t.Errorf("the check of links asked %q, want one ask of the id", f.imageAsks)
	}
}

// A start refuses a config whose id is no id: it goes to podman's command line.
func TestAStartRefusesAConfigWithNoID(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","config":{"name":"localhost/client:dev","id":"--privileged","layers":1}}`, nil)
	wantCode(t, w, service.InvalidArgument)
	if len(f.started) != 0 {
		t.Errorf("the units %v started", f.started)
	}
}

// An image that the host no longer has is refused with the word to bind again.
func TestAStartOfABoundImageThatIsGoneSaysToBindItAgain(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.imageAnswer = func([]string) ([]byte, error) { return nil, io.ErrUnexpectedEOF }
	f.inspect = func(string) (int, string) { return http.StatusNotFound, `{"cause":"image not known"}` }
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","config":{"name":"localhost/client:dev","id":"`+imageID+`","layers":1}}`, nil)
	wantCode(t, w, service.InvalidArgument)
	if !strings.Contains(w.Body.String(), "bind its word again") {
		t.Errorf("the answer is %s", w.Body)
	}
}

// CheckImage gives the config of the image and gives the image a name of the
// Runner's own.
func TestCheckImageReadsTheConfigAndNamesTheImage(t *testing.T) {
	h, f, _ := newRunner(t)
	f.inspect = func(string) (int, string) {
		return http.StatusOK, `{"Id":"` + imageID + `","RootFS":{"Layers":["a","b"]},"Config":{"User":"u","WorkingDir":"/w","StopSignal":"SIGINT","Env":["A=1"],"Entrypoint":["e"],"Cmd":["c"],"Labels":{"devcontainer.metadata":"[]"}}}`
	}
	var got ImageConfig
	call(t, h, "/sealab.runner.Write/CheckImage", `{"image":"localhost/client:dev"}`, &got)
	want := `{"name":"localhost/client:dev","id":"` + imageID + `","layers":2,"workdir":"/w","user":"u","label":"[]","stop_signal":"SIGINT","env":["A=1"],"entrypoint":["e"],"cmd":["c"]}`
	if b, _ := json.Marshal(got); string(b) != want {
		t.Errorf("CheckImage answers %s, want %s", b, want)
	}
	if runs := podmanRuns(f); !slices.Equal(runs, []string{"tag " + imageID + " " + boundName}) {
		t.Errorf("podman ran %q", runs)
	}
}

// CheckImage refuses an image that the host lacks, one with no layer, one whose
// config is too large, and a name that is no full name, and names none of them.
func TestCheckImageRefusesAnImageThatNoStartCanRun(t *testing.T) {
	large := func(n int) string {
		return `{"Id":"` + imageID + `","RootFS":{"Layers":["a"]},"Config":{"Env":["` + strings.Repeat("x", n) + `"]}}`
	}
	for name, c := range map[string]struct {
		image  string
		status int
		body   string
		want   string
	}{
		"missing":      {"localhost/i", http.StatusNotFound, `{"cause":"image not known"}`, "the host has no image localhost/i"},
		"no layer":     {"localhost/i", http.StatusOK, `{"Id":"` + imageID + `","RootFS":{"Layers":[]}}`, "has no layer"},
		"too large":    {"localhost/i", http.StatusOK, large(maxImageConfig), "larger than"},
		"a short name": {"ubuntu", http.StatusOK, large(1), "not an image name"},
	} {
		h, f, _ := newRunner(t)
		f.inspect = func(string) (int, string) { return c.status, c.body }
		w := call(t, h, "/sealab.runner.Write/CheckImage", `{"image":"`+c.image+`"}`, nil)
		wantCode(t, w, service.InvalidArgument)
		if !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: the answer is %s", name, w.Body)
		}
		if runs := podmanRuns(f); len(runs) != 0 {
			t.Errorf("%s: podman ran %q", name, runs)
		}
	}
	// The largest config that passes.
	h, f, _ := newRunner(t)
	overhead, _ := json.Marshal(ImageConfig{Name: "localhost/i", ID: imageID, Layers: 1, Env: []string{""}})
	f.inspect = func(string) (int, string) { return http.StatusOK, large(maxImageConfig - len(overhead)) }
	var got ImageConfig
	call(t, h, "/sealab.runner.Write/CheckImage", `{"image":"localhost/i"}`, &got)
	if got.ID != imageID {
		t.Errorf("a config of %d bytes is refused", maxImageConfig)
	}
}

// KeepImages names each image of the call that has no name of the Runner's own,
// takes each other such name away, and leaves every other name.
func TestKeepImagesNamesTheImagesOfTheCallAndNoOther(t *testing.T) {
	h, f, _ := newRunner(t)
	gone := "3333333333333333333333333333333333333333333333333333333333333333"
	f.imageList = `[{"Id":"` + imageID + `","RepoTags":["localhost/client:dev","` + boundName + `"]},` +
		`{"Id":"` + gone + `","RepoTags":["localhost/sealab-bound:` + gone + `","localhost/sealab-bound-other:` + gone + `"]}]`
	call(t, h, "/sealab.runner.Write/KeepImages", `{"ids":["`+imageID+`","`+anotherID+`"]}`, &struct{}{})
	want := []string{"tag " + anotherID + " localhost/sealab-bound:" + anotherID, "untag " + gone + " localhost/sealab-bound:" + gone}
	if got := podmanRuns(f); !slices.Equal(got, want) {
		t.Errorf("podman ran %q, want %q", got, want)
	}
	wantCode(t, call(t, h, "/sealab.runner.Write/KeepImages", `{"ids":["x"]}`, nil), service.InvalidArgument)
}

// A start with a config takes the command and the user from it, and reads none
// from the image. The stop signal is podman's to read from the image of the
// config's id.
func TestAStartTakesTheCommandAndTheUserFromItsConfig(t *testing.T) {
	m := newMounted(t)
	argv := m.run(t, `,"config":{"name":"localhost/client:dev","id":"`+imageID+`","layers":1,"label":"{\"remoteUser\":\"node\"}","stop_signal":"SIGWINCH","env":["PATH=/opt"],"entrypoint":["/sealab-proxy","--"],"cmd":["c"]}`)
	if got, want := after(argv), []string{imageID, "--", "c"}; !slices.Equal(got, want) {
		t.Errorf("after \"--\" the run has %q, want %q", got, want)
	}
	if got := options(argv, "--user"); !slices.Equal(got, []string{"--user=node"}) {
		t.Errorf("the run has %q", got)
	}
	if got := options(argv, "--env=PATH="); len(got) != 1 || !strings.HasSuffix(got[0], ":/opt") {
		t.Errorf("the run has %q, want the PATH of the config", got)
	}
	argv = m.run(t, `,"config":{"name":"localhost/client:dev","id":"`+imageID+`","layers":1,"user":"vscode","label":"{\"remoteUser\":\"node\"}","cmd":["c"]}`)
	if got := options(argv, "--user"); len(got) != 0 {
		t.Errorf("with a user in the config, the run has %q", got)
	}
}

// The WORKDIR of a config is checked as that of an image is.
func TestAStartRefusesTheWorkdirOfItsConfig(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","config":{"name":"localhost/client:dev","id":"`+imageID+`","layers":1,"workdir":"a/../b"}}`, nil)
	wantCode(t, w, service.InvalidArgument)
	if !strings.Contains(w.Body.String(), "WORKDIR") || len(f.started) != 0 {
		t.Errorf("the answer is %s, the units %v", w.Body, f.started)
	}
}

// An image that cannot be given the name that keeps it is refused.
func TestCheckImageRefusesAnImageThatItCannotName(t *testing.T) {
	h, f, _ := newRunner(t)
	f.answer = func([]string) ([]byte, error) { return nil, errors.New("unit failed") }
	wantCode(t, call(t, h, "/sealab.runner.Write/CheckImage", `{"image":"localhost/client:dev"}`, nil), service.Internal)
}
