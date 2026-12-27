package runner

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// askedOf is a Systemd whose questions to podman a test answers.
type askedOf struct {
	*Systemd
	answer func(argv []string) []byte
}

func (a askedOf) Ask(_ context.Context, _ string, argv []string) ([]byte, error) {
	if isSeatAsk(argv) {
		return []byte("yes\n"), nil
	}
	return a.answer(argv), nil
}

// An ask of the image gets the answer of an image that the host does not have.
func (a askedOf) Read(context.Context, string, []string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("missing\x00")), nil
}

// The whole call to systemd of a start that names no tether: each property of
// the task's unit and its slices, no logger and no auxiliary unit. The
// expected text in testdata is what a Start with no member tethers makes, so a
// change to it is a change of every task that has no tether.
func TestAStartWithNoTetherMakesTheUnitsOfATaskWithNone(t *testing.T) {
	answer := func(argv []string) []byte {
		switch {
		case slices.Contains(argv, "--filter=label="+VolumeLabel):
			return []byte(`[{"Name":"sealab-vol-team-src","Mountpoint":"/srv/src","Labels":{"sealab.volume":"team.src"}},` +
				`{"Name":"sealab-vol-team-cache","Mountpoint":"/srv/cache","Labels":{"sealab.volume":"team.cache"}}]`)
		case slices.Contains(argv, "--filter=label="+RealmLabel):
			return []byte("[]")
		case argv[1] == "unshare" && argv[2] == "stat":
			return []byte(strings.Repeat("directory\n", len(argv)-slices.Index(argv, "--")-1))
		}
		t.Errorf("podman was asked %q", argv)
		return nil
	}
	label := "work a"
	for _, c := range []struct {
		name string
		in   StartInput
	}{
		{"bare", StartInput{ID: "ab12", Image: "localhost/client:dev"}},
		{"full", StartInput{
			ID: "ab12", Image: "localhost/client:dev", Args: []string{"sh", "-c", "echo $X"},
			Env: map[string]string{"X": "1"}, Label: &label, Workdir: "/vol/src/w",
			MemoryMax: 256 << 20, ProcessesMax: 128, CPUMax: 1500,
			Network: "pasta:-T,8080", Devices: []string{"nvidia.com/gpu=0"}, Serve: true,
			Volumes: []Volume{{Name: "team.src", Path: "/vol/src", Part: "d"}, {Name: "team.cache", Path: "/vol/cache", Mode: "ro"}},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			bus, m := newWireBus(t)
			realms, output := t.TempDir(), t.TempDir()
			if err := os.MkdirAll(filepath.Join(realms, c.in.ID, serveDir), 0o700); err != nil {
				t.Fatal(err)
			}
			r := &Runner{Manager: askedOf{m, answer}, Podman: "/usr/bin/podman", Realms: realms, Output: output,
				SystemdCat: "/usr/bin/systemd-cat", SealabTether: "/opt/sealab-tether"}
			body, err := json.Marshal(c.in)
			if err != nil {
				t.Fatal(err)
			}
			call(t, service.Handler(r.Services()...), "/"+WriteService+"/Start", string(body), &startOutput{})
			got := bus.render(t, realms, "$REALMS", output, "$OUTPUT")
			want, err := os.ReadFile(filepath.Join("testdata", "notether-"+c.name+".txt"))
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("the calls\n%s\nwant\n%s", got, want)
			}
		})
	}
}
