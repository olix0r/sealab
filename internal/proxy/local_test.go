package proxy

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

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
