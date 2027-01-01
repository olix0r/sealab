package proxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find/findtest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
)

// Fronts of one task can start at once, as "claude a & claude b" does: one of
// them serves the address, and each other one finds it served.
func TestProgramsThatStartAtOnceDoNotFightForAnAddress(t *testing.T) {
	socket := standIn(t, &findtest.Stand{Layout: findtest.Paths})
	for _, name := range []string{"anthropic", "openai"} {
		for range 100 {
			k, _ := Lookup(name)
			k.DefaultService = "/s/messages"
			k.Protocol = "anthropic.com/messages/v1"
			if k.Network == "tcp" {
				k.Address = freeAddress(t)
			}
			l := Local{Socket: socket, Dir: filepath.Join(shortDir(t), "addr"), Kind: &k, Path: "/s/messages"}
			var start, done sync.WaitGroup
			start.Add(1)
			served := make([]*Served, 4)
			for i := range served {
				done.Go(func() {
					start.Wait()
					s, err := l.Serve(context.Background())
					if err != nil {
						t.Error(err)
					}
					served[i] = s
				})
			}
			start.Done()
			done.Wait()
			n := 0
			for _, s := range served {
				if s.Serving() {
					n++
				}
				s.Close()
			}
			if n != 1 {
				t.Errorf("%s: %d programs serve the address, want 1", name, n)
			}
			if t.Failed() {
				return
			}
		}
	}
}

// An address of OTLP that a proxy serves for the same path is left to it, as
// below a sealab-proxy, and one of another path is no address of this program.
func TestAnAddressOfOTLPThatAProxyServesIsUsedForItsPathAlone(t *testing.T) {
	stand := &findtest.Stand{Layout: findtest.Paths, Described: map[string]string{"/x/otlp": otlp.Protocol}}
	l := Local{Socket: standIn(t, stand), Dir: filepath.Join(shortDir(t), "addr"), Telemetry: "/s/telemetry", OTLPAddress: freeAddress(t)}
	first, err := l.Serve(context.Background())
	defer first.Close()
	if err != nil || !first.Serving() {
		t.Fatal(first.Serving(), err)
	}
	second, err := l.Serve(context.Background())
	defer second.Close()
	if err != nil || second.Serving() {
		t.Errorf("the same path: serving %v, %v", second.Serving(), err)
	}
	l.Telemetry = "/x/otlp"
	third, err := l.Serve(context.Background())
	defer third.Close()
	if !errors.Is(err, ErrNoAddress) || third.Serving() {
		t.Errorf("another path: serving %v, %v", third.Serving(), err)
	}
}

// With no kind, the address of OTLP is the whole of what the program asks for:
// a path that the realm does not hold is an error, and not a run with no
// address.
func TestWithNoKindAPathThatTheRealmLostIsAnError(t *testing.T) {
	l := Local{Socket: standIn(t, &findtest.Stand{Layout: findtest.Paths}), Dir: filepath.Join(shortDir(t), "addr"), Telemetry: "/x/gone", OTLPAddress: freeAddress(t)}
	s, err := l.Serve(context.Background())
	defer s.Close()
	if !errors.Is(err, ErrNoService) || s.Serving() {
		t.Errorf("serving %v, %v", s.Serving(), err)
	}
}

// A proxy at its bound of connections gives no mark, and it serves still: a
// program that is not the entry point leaves it the address.
func TestAnAddressOfAProxyAtItsBoundIsLeftToIt(t *testing.T) {
	for _, name := range []string{"anthropic", "openai"} {
		k, _ := Lookup(name)
		if k.Network == "tcp" {
			k.Address = freeAddress(t)
		}
		k.Connections = 1
		socket := standIn(t, &findtest.Stand{Layout: findtest.Paths, Described: map[string]string{"/x/kind": k.Protocol}})
		dir := filepath.Join(shortDir(t), "addr")
		ln, err := k.Listen(dir, "/x/kind")
		if err != nil {
			t.Fatal(err)
		}
		srv := serve(ln, k, http.NotFoundHandler(), time.Minute)
		defer srv.Close()
		busy, err := net.Dial(k.Network, k.LocalAddress(dir))
		if err != nil {
			t.Fatal(err)
		}
		defer busy.Close()
		s, err := Local{Socket: socket, Dir: dir, Kind: &k, Path: "/x/kind"}.Serve(context.Background())
		defer s.Close()
		if err != nil || s.Serving() {
			t.Errorf("%s: serving %v, %v", name, s.Serving(), err)
		}
	}
}

// A holder that gives no answer, as a proxy that is stopped, fails with a line
// that does not say what the holder is.
func TestAHolderThatDoesNotAnswerIsNamedAsSuch(t *testing.T) {
	for _, name := range []string{"anthropic", "openai"} {
		k, _ := Lookup(name)
		dir := shortDir(t)
		if k.Network == "tcp" {
			k.Address = freeAddress(t)
		}
		// The system takes each connection, and nothing accepts it.
		ln, err := net.Listen(k.Network, k.LocalAddress(dir))
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		socket := standIn(t, &findtest.Stand{Layout: findtest.Paths, Described: map[string]string{"/x/kind": k.Protocol}})
		s, err := Local{Socket: socket, Dir: dir, Kind: &k, Path: "/x/kind"}.Serve(context.Background())
		defer s.Close()
		want := "the address " + k.LocalAddress(dir) + " of the kind " + name + " is held by a program that did not answer as a sealab-proxy within 1 second: it can be another program, or a proxy that is stopped or has no free connection"
		if !errors.Is(err, ErrNoAddress) || err.Error() != want || s.Serving() {
			t.Errorf("%s: serving %v, %v", name, s.Serving(), err)
		}
	}
}
