package linker

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/telemetry"
	"tangled.org/olix0r.net/sealab/service"
)

// The same call by the relay and on a handed connection has the same status and
// the same bytes: the Linker's of the first, and the server's of the second. The
// host finds the second by its own name of the server, as it finds the first,
// though the caller holds the server by another name.
func TestACallHasTheSameStatusAndBytesByBothRoadsThroughTheTether(t *testing.T) {
	usage, err := telemetry.New(telemetry.Config{Name: host.TelemetryWriteName, ReadName: usageService, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { usage.Close() })
	f := newStandInFixture(t, func(c *Config) {
		hosts := c.Services.(*fakeHost)
		hosts.put(host.TelemetryWriteName, service.Handler(usage.Services()...))
		hosts.put(usageService, service.Handler(usage.ReadServices()...))
	})
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"svc","bind":{"/`+host.TelemetryWriteName+`":"/`+host.TelemetryWriteName+`"}}`)
	f.daemon = callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv","realm":"svc","image":"img","args":["run"],"serve":["model"]}`)["id"].(string)
	serveDir := f.serveDir(t, f.daemon)

	spans := service.NewSpanSender(socketOf(f.dir, lastTaskOf(f.fr, f.daemon)), slog.New(slog.DiscardHandler))
	t.Cleanup(spans.Close)
	server := &http.Server{Handler: service.Handler(service.Service{Name: "model", Description: "d", FirstLine: true, Endpoints: []service.Endpoint{
		{Name: "Ask", Description: "d", Call: service.Typed(func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil })},
		{Name: "Lost", Description: "d", Call: service.Typed(func(context.Context, struct{}) (struct{}, error) {
			return struct{}{}, service.Errorf(service.NotFound, "no such thing")
		})},
	}})}
	socket := filepath.Join(serveDir, "model.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(socket, 0o666); err != nil {
		t.Fatal(err)
	}
	go server.Serve(service.ReadFirstLine(server, time.Minute, spans)(ln))
	t.Cleanup(func() { server.Close() })

	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/main.model":"./svc/model"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"svc","bind":{"/alias":"/main.model"}}`)
	tether, control := newStandInTether(t, f, "svc")
	control.start(t)

	const body = `{    }`
	type answered struct {
		Status    int   `json:"status"`
		BytesUp   int64 `json:"bytes_up"`
		BytesDown int64 `json:"bytes_down"`
	}
	relayed := map[string]answered{}
	for i, endpoint := range []string{"Ask", "Lost"} {
		mustCall(t, socketCaller(socketOf(f.dir, tether.task)), "POST", "/alias/"+endpoint, body)
		control.say(t, -1, named(recordOpen, uint32(i+1), "alias")...)
		kind, _, fd := control.record(t)
		if kind != recordConn || fd < 0 {
			t.Fatalf("the Linker sends a record %d with the descriptor %d", kind, fd)
		}
		// The task's end of the connection, which the tether holds.
		mine, err := unix.Dup(fd)
		if err != nil {
			t.Fatal(err)
		}
		file := os.NewFile(uintptr(mine), "conn")
		conn, err := net.FileConn(file)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(conn, "POST /"+endpoint+" HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 6\r\n\r\n"+body)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
	}
	eventually(t, "the lines of the relayed calls", func() bool {
		for _, line := range strings.Split(f.log.String(), "\n") {
			var l struct {
				answered
				Msg, Service, Endpoint string
			}
			if json.Unmarshal([]byte(line), &l) == nil && l.Msg == "call" && l.Service == "alias" {
				relayed[l.Endpoint] = l.answered
			}
		}
		return len(relayed) == 2
	})

	var calls []any
	eventually(t, "the handed calls at the host's name", func() bool {
		calls, _ = callOK(t, root, "/"+usageService+"/Calls", `{"service":"main.model"}`)["calls"].([]any)
		return len(calls) == 2
	})
	for _, c := range calls {
		c, _ := c.(map[string]any)
		endpoint, _ := c["endpoint"].(string)
		var got answered
		data, _ := json.Marshal(c)
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if want := relayed[endpoint]; got != want || want.BytesUp != int64(len(body)) || want.BytesDown == 0 {
			t.Errorf("%s: the handed call states %+v, and the relayed one %+v", endpoint, got, want)
		}
	}
}
