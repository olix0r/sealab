package linker

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// BenchmarkCall measures one call: down a path of three realms to a daemon's
// name, and of a name of the system that the maker lends down three realms.
func BenchmarkCall(b *testing.B) {
	temp := func() string {
		dir, err := os.MkdirTemp("", "sl")
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { os.RemoveAll(dir) })
		return dir
	}
	fr, dir, state := newFakeRunner(), temp(), temp()
	if err := writeRootRecord(state, rootRecord); err != nil {
		b.Fatal(err)
	}
	l, err := New(Config{Services: testTable(), Read: outputStandIn(), Runner: fr, RealmDir: dir, SocketDir: temp(), StateDir: state, noWatch: true})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { l.Close() })
	root := rootCaller(l)
	call := func(path, body string) string {
		a, err := root("POST", path, body)
		if err != nil || a.status != http.StatusOK {
			b.Fatalf("%s %s: %d %s %v", path, body, a.status, a.body, err)
		}
		var out struct{ ID string }
		if err := json.Unmarshal(a.body, &out); err != nil {
			b.Fatal(err)
		}
		return out.ID
	}
	for _, name := range []string{"a", "a/b", "a/b/c"} {
		call(realmSvc+"/New", `{"name":"`+name+`","bind":["/sealab.realm"],"images":{"img":"img"}}`)
	}
	daemon := call(taskSvc+"/NewDaemon", `{"name":"srv","realm":"a/b/c","image":"img","args":["run"],"serve":["echo"]}`)
	call(realmSvc+"/Bind", `{"realm":"a/b","bind":{"/again":"./c/echo"}}`)
	call(realmSvc+"/Bind", `{"realm":"a","bind":{"/bot":"./b/c/echo"}}`)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		var started bool
		for _, c := range fr.callLog() {
			started = started || strings.HasPrefix(c, "Start ") && strings.Contains(c, daemon)
		}
		if started {
			break
		}
		if time.Now().After(deadline) {
			b.Fatal("the daemon did not start")
		}
	}
	serve := filepath.Join(dir, lastTaskOf(fr, daemon), "serve")
	if err := os.MkdirAll(serve, 0o777); err != nil {
		b.Fatal(err)
	}
	ln, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: filepath.Join(serve, "echo.sock"), Net: "unixpacket"})
	if err != nil {
		b.Fatal(err)
	}
	if err := os.Chmod(serve, 0o777); err != nil {
		b.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(serve, "echo.sock"), 0o666); err != nil {
		b.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "{}") })}
	go srv.Serve(ln)
	b.Cleanup(func() { srv.Close() })
	realmOfRun := func(realm string) *Realm {
		id := call(taskSvc+"/Spawn", `{"realm":"`+realm+`","image":"img"}`)
		l.mu.Lock()
		c := l.realms[id]
		l.mu.Unlock()
		m, err := l.realmOf(c, id, c.path, c.held)
		if err != nil {
			b.Fatal(err)
		}
		return m
	}
	for _, x := range []struct{ name, realm, path string }{
		{"daemon", "a", "/bot/Call"},
		{"system", "a/b/c", "/sealab.realm/List"},
	} {
		m := realmOfRun(x.realm)
		b.Run(x.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				w := httptest.NewRecorder()
				m.ServeHTTP(w, httptest.NewRequest("POST", x.path, strings.NewReader("{}")))
				if w.Code != http.StatusOK {
					b.Fatalf("%s: %d %s", x.path, w.Code, w.Body)
				}
			}
		})
	}
}
