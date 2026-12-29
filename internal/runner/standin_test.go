//go:build cgo

package runner_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/telemetry"
	"tangled.org/olix0r.net/sealab/service"
)

// The client, the stand-in and the relay of the tests with podman speak to a real
// Linker as sealab.olix0r.net/connect/v1 states it. A host with no podman skips
// those tests, and learns here that their two ends still work.
func TestTheEndsOfTheTestsWithPodmanSpeakToTheLinker(t *testing.T) {
	sockets, services := shortDir(t), shortDir(t)
	runnerSocket, rootSocket := filepath.Join(sockets, "runner.sock"), filepath.Join(sockets, "root.sock")
	log := slog.New(slog.DiscardHandler)
	// A Runner with no task.
	serve(t, "the Runner", func(ctx context.Context) error {
		return service.ServeUnix(ctx, runnerSocket, &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"tasks":[]}`)
		})})
	}, runnerSocket)
	held := newStandIn(t, services, heldService)
	far := connecttest.New(t)
	far.Serve("/far", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"service":"far","description":"d","endpoints":[]}`)
			return
		}
		fmt.Fprintf(w, "%s %q", r.URL.Path, r.Header.Values(service.ScopeHeader))
	}))
	root := newClient(rootSocket)
	relay(t, services, "model", far.Socket, "/far", func() *client { return root })
	svc, err := telemetry.New(telemetry.Config{Name: host.TelemetryWriteName, ReadName: "reader", Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	for name, list := range map[string][]service.Service{host.TelemetryWriteName: svc.Services(), "reader": svc.ReadServices()} {
		if err := os.MkdirAll(filepath.Join(services, name), 0o700); err != nil {
			t.Fatal(err)
		}
		socket := filepath.Join(services, name, host.SocketName)
		serve(t, name, func(ctx context.Context) error {
			return service.ServeAt(ctx, socket, name, service.NewServer(service.Handler(list...)))
		}, socket)
	}
	dir, err := host.OpenDir(services)
	if err != nil {
		t.Fatal(err)
	}
	l, err := linker.New(linker.Config{
		Services: linker.HostDir(dir, log), Read: linker.Upstream(runnerSocket), Runner: linker.NewRunnerClient(runnerSocket, log),
		RealmDir: shortDir(t), SocketDir: sockets, StateDir: filepath.Join(t.TempDir(), "state"), Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	serve(t, "the root realm", func(ctx context.Context) error {
		return service.ServeUnixWith(ctx, rootSocket, linker.NewServer(l.Root(), nil), l.Listener)
	}, rootSocket)
	t.Cleanup(func() { l.Close() })

	if got := root.raw(t, "Call", "/"+heldService+"/Call", `{}`); !strings.Contains(got, held.token) {
		t.Errorf("the stand-in answers %q", got)
	}
	if calls := held.posts(); len(calls) != 1 || calls[0].path != "/"+heldService+"/Call" || !slices.Equal(calls[0].realm, []string{"/"}) {
		t.Errorf("the stand-in saw %+v", calls)
	}
	var tasks struct{ Tasks []shownTask }
	root.call(t, "List", "/sealab.task/List", `{}`, &tasks)
	if got := root.raw(t, "Messages", "/model/Messages", `{}`); got != "/Messages []" {
		t.Errorf("the relay answers %q", got)
	}
	// The Linker's span of the connection can come after that of the relay.
	var usage telemetry.UsageOutput
	for end := time.Now().Add(10 * time.Second); len(usage.Rows) == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		root.call(t, "Usage", "/reader/Usage", `{}`, &usage)
	}
	if len(usage.Rows) != 1 || usage.Rows[0].Path != "/" || usage.Rows[0].Model != relayedModel || usage.Rows[0].Calls != 1 || usage.Rows[0].OutputTokens != 1 {
		t.Errorf("Usage gives %+v", usage.Rows)
	}
}
