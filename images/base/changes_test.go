package base

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tangled.org/olix0r.net/sealab/internal/bsky"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// The log of the stand-in for Jetstream: the changes of made-up accounts, with
// the sequence numbers first to last.
const (
	first = 100
	last  = 129
)

func didOf(seq int) string { return fmt.Sprintf("did:plc:%024d", seq) }

// jetstream is a stand-in for Jetstream. A connection gets each change from
// its cursor (inclusive) to last, and then waits for the client to go.
func jetstream(t *testing.T, open *atomic.Int32) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		open.Add(1)
		defer open.Add(-1)
		defer c.CloseNow()
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() { c.Read(ctx); cancel() }()
		from := first
		if v := r.URL.Query().Get("cursor"); v != "" {
			from, _ = strconv.Atoi(v)
		}
		for seq := from; seq <= last; seq++ {
			msg := fmt.Sprintf(`{"$type":"message","payload":{"$type":"network.bsky.jetstream.subscribeEvents#commit","seq":%d,"did":%q,"time":"2026-12-16T22:21:31.162537Z","operation":"update","collection":"app.bsky.actor.profile","rkey":"self","record":{"displayName":"n%d"},"cid":"bafyx"}}`, seq, didOf(seq), seq)
			if c.Write(ctx, websocket.MessageText, []byte(msg)) != nil {
				return
			}
		}
		<-ctx.Done()
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse("ws://" + strings.TrimPrefix(srv.URL, "http://"))
	return u
}

// Two runs of a program read the changes of a stand-in for Jetstream through
// the service and the module. The first stops in the middle, with no close of
// its stream, and the second goes on from its cursor: together they get each
// change once and in order.
func TestAProgramThatStopsGoesOnFromItsCursorAndGetsEachChangeOnce(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	var open atomic.Int32
	origin := jetstream(t, &open)
	svc := service.Handler(bsky.New(bsky.Config{Name: "bsky.read", Origin: mustOrigin(t, "http://127.0.0.1:1"), ImageOrigin: mustOrigin(t, "http://127.0.0.1:1"), StreamOrigin: origin}))
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	// The Linker sets the scope of each call that it forwards.
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(service.ScopeHeader, "/")
		svc.ServeHTTP(w, r)
	})}
	go srv.Serve(l)
	defer srv.Close()
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	const program = `
import json, os, sys, sealab
body = {"cursor": sys.argv[1]} if sys.argv[1] else {}
stop = int(sys.argv[2])
got, cursor = [], sys.argv[1]
for line in sealab.stream("bsky.read", "Changes", body):
    if "change" not in line:
        continue
    got.append(line["change"]["did"])
    cursor = line["cursor"]
    if len(got) == stop:
        print(json.dumps({"got": got, "cursor": cursor}), flush=True)
        os._exit(0)
raise SystemExit("the stream ended")
`
	runWith := func(cursor string, n int) (got []string, next string) {
		ctx, cancel := context.WithTimeout(context.Background(), pythonLimit)
		defer cancel()
		cmd := exec.CommandContext(ctx, py, "-S", "-B", "-c", program, cursor, strconv.Itoa(n))
		cmd.Env = []string{"PYTHONPATH=" + here, "SEALAB_SOCKET=" + socket}
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		var r struct {
			Got    []string
			Cursor string
		}
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return r.Got, r.Cursor
	}
	a, cursor := runWith("100", 10)
	b, _ := runWith(cursor, last-first+1-10)
	var want []string
	for seq := first; seq <= last; seq++ {
		want = append(want, didOf(seq))
	}
	if all := append(a, b...); !reflect.DeepEqual(all, want) {
		t.Errorf("the two runs got %v, want %v", all, want)
	}
	for i := 0; open.Load() != 0; i++ {
		if i > 100 {
			t.Fatalf("%d connections to Jetstream stay open after both programs ended", open.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func mustOrigin(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := bsky.ParseOrigin(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
