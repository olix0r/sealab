//go:build cgo

package runner_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/telemetry"
	"tangled.org/olix0r.net/sealab/service"
)

// The client, the stand-in and the relay of the tests with podman speak to a real
// Linker as sealab.olix0r.net/connect/v1 states it. A host with no podman skips
// those tests, and learns here that their two ends still work.
func TestTheEndsOfTheTestsWithPodmanSpeakToTheLinker(t *testing.T) {
	held, unheld, standIns := newStandIns(t)
	root, _ := newOpenLinker(t, standIns)
	if got := root.raw(t, "Call", "/"+heldService+"/Call", `{}`); !strings.Contains(got, held.token) {
		t.Errorf("the stand-in answers %q", got)
	}
	if calls := held.posts(); len(calls) != 1 || calls[0].path != "/"+heldService+"/Call" || !slices.Equal(calls[0].realm, []string{"/"}) {
		t.Errorf("the stand-in saw %+v", calls)
	}
	if got := root.raw(t, "Call of the other", "/"+unheldService+"/Call", `{}`); !strings.Contains(got, unheld.token) {
		t.Errorf("the other stand-in answers %q", got)
	}
	var tasks struct{ Tasks []shownTask }
	root.call(t, "List", "/sealab.task/List", `{}`, &tasks)

	far := connecttest.New(t)
	far.Serve("/far", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"service":"far","description":"d","endpoints":[]}`)
			return
		}
		fmt.Fprintf(w, "%s %q", r.URL.Path, r.Header.Values(service.ScopeHeader))
	}))
	svc, err := telemetry.New(telemetry.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	root, realms := newOpenLinker(t, serveTelemetry(t, svc))
	root.call(t, "Bind of an image", "/sealab.realm/Bind", `{"images":{"base":"localhost/base"}}`, &struct{}{})
	relay(t, root, realms, "base", far.Socket, "/far", "sleep", "infinity")
	if got := root.raw(t, "Messages", "/"+relayName+"/Messages", `{}`); got != "/Messages []" {
		t.Errorf("the relay answers %q", got)
	}
	// The Linker's span of the connection can come after that of the relay.
	var usage telemetry.UsageOutput
	for end := time.Now().Add(10 * time.Second); len(usage.Rows) == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		root.call(t, "Usage", "/"+reader+"/Usage", `{}`, &usage)
	}
	if len(usage.Rows) != 1 || usage.Rows[0].Path != "/" || usage.Rows[0].Model != relayedModel || usage.Rows[0].Calls != 1 || usage.Rows[0].OutputTokens != 1 {
		t.Errorf("Usage gives %+v", usage.Rows)
	}
}

// openRunner is a Runner for a Linker that starts and stops nothing: each task
// that the Linker starts is open, and none ends.
type openRunner struct{ linker.RunnerClient }

func (openRunner) Start(context.Context, service.RealmPath, runner.StartInput) error { return nil }
func (openRunner) CheckImage(_ context.Context, name string) (runner.ImageConfig, error) {
	return runner.ImageConfig{Name: name, ID: strings.Repeat("a", 64), Layers: 1}, nil
}
func (openRunner) KeepImages(context.Context, []string) error                        { return nil }
func (openRunner) Make(context.Context, service.RealmPath, runner.MakeInput) error   { return nil }
func (openRunner) Limit(context.Context, service.RealmPath, runner.LimitInput) error { return nil }
func (openRunner) Get(_ context.Context, _ service.RealmPath, id string, _ bool) (runner.Task, error) {
	return runner.Task{ID: id, State: runner.StateRunning}, nil
}
func (openRunner) List(context.Context, service.RealmPath, bool) ([]runner.Task, error) {
	return nil, nil
}
func (openRunner) Wait(ctx context.Context, _ service.RealmPath, _ string, _ int) (runner.WaitOutput, error) {
	<-ctx.Done()
	return runner.WaitOutput{}, ctx.Err()
}
func (openRunner) Volumes(context.Context) ([]string, map[string]string, error) {
	return nil, nil, nil
}

// newOpenLinker returns a client of the root of a real Linker over openRunner,
// with telemetry at the socket given, and the directory of its realms.
func newOpenLinker(t *testing.T, telemetrySocket string) (root *client, realms string) {
	t.Helper()
	sockets, realms := shortDir(t), shortDir(t)
	rootSocket := filepath.Join(sockets, "root.sock")
	l, err := linker.New(linker.Config{
		Telemetry: telemetrySocket, Read: http.NotFoundHandler(), Runner: openRunner{},
		RealmDir: realms, SocketDir: sockets, StateDir: filepath.Join(t.TempDir(), "state"), Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	serve(t, "the root realm", func(ctx context.Context) error {
		return service.ServeUnixWith(ctx, rootSocket, linker.NewServer(l.Root(), nil), l.Listener)
	}, rootSocket)
	t.Cleanup(func() { l.Close() })
	return newClient(rootSocket), realms
}
