package sealab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The log of the stand-in: the changes of made-up accounts, with the sequence
// numbers first to last.
const (
	first = 100
	last  = 129
)

func didOf(seq int) string { return fmt.Sprintf("did:plc:%024d", seq) }

// changes is a stand-in for a service with a stream that goes on from a
// cursor. Each line holds one change and the cursor of the next one. A call
// gets each change from its cursor to last, and then waits for the caller to
// go. open counts the calls that wait.
func changes(open *atomic.Int32) http.Handler {
	call := service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Cursor string }
		body, err := io.ReadAll(r.Body)
		if err != nil || json.Unmarshal(body, &in) != nil {
			return
		}
		seq, err := strconv.Atoi(in.Cursor)
		if err != nil {
			return
		}
		open.Add(1)
		defer open.Add(-1)
		w.Header().Set("Content-Type", "application/x-ndjson")
		for ; seq <= last; seq++ {
			fmt.Fprintf(w, `{"change":{"did":%q},"cursor":"%d"}`+"\n", didOf(seq), seq+1)
		}
		if http.NewResponseController(w).Flush() != nil {
			return
		}
		<-r.Context().Done()
	}))
	return service.Handler(service.Service{
		Name:        "bsky.read",
		Description: "A stand-in with a stream.",
		Endpoints:   []service.Endpoint{{Name: "Changes", Description: "Gives the changes.", Call: call}},
	})
}

// Two runs of a program read the changes of a stand-in through the service
// framework and the module. The first stops in the middle, with no close of
// its stream, and the second goes on from its cursor: together they get each
// change once and in order.
func TestAProgramThatStopsGoesOnFromItsCursorAndGetsEachChangeOnce(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is missing")
	}
	var open atomic.Int32
	svc := changes(&open)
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
			t.Fatalf("%d calls stay open after both programs ended", open.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
