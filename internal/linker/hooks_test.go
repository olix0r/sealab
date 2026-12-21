package linker

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// hooks runs a function once, inside the log call of the first line with a
// message and a realm: the Linker is then at that point of its work, and holds
// what it holds there.
type hooks struct {
	mu sync.Mutex
	on map[string]func()
}

func (h *hooks) at(msg, realm string, f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.on[msg+" "+realm] = f
}

type hookHandler struct {
	slog.Handler
	h *hooks
}

func (h hookHandler) Handle(ctx context.Context, r slog.Record) error {
	var realm string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "realm" {
			realm = a.Value.String()
		}
		return true
	})
	h.h.mu.Lock()
	f := h.h.on[r.Message+" "+realm]
	delete(h.h.on, r.Message+" "+realm)
	h.h.mu.Unlock()
	if f != nil {
		f()
	}
	return h.Handler.Handle(ctx, r)
}

func (h hookHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return hookHandler{h.Handler.WithAttrs(as), h.h}
}

func (h hookHandler) WithGroup(n string) slog.Handler {
	return hookHandler{h.Handler.WithGroup(n), h.h}
}

// restartHooked is restart with a log that runs hooks, and mod on the config.
func (f *serveFixture) restartHooked(t *testing.T, set map[string]map[string]any, mod func(*Config)) *hooks {
	t.Helper()
	hs := &hooks{on: map[string]func(){}}
	if err := f.l.Close(); err != nil {
		t.Fatal(err)
	}
	f.seenCalls = len(f.fr.callLog())
	for id, m := range set {
		putRecord(t, f.l, id, m)
	}
	f.l = relink(t, f.fr, f.l, func(c *Config) {
		f.config(c)
		c.Log = slog.New(hookHandler{slog.NewJSONHandler(f.log, nil), hs})
		if mod != nil {
			mod(c)
		}
	})
	return hs
}

// restores fails the test when the realm ref does not restore after a restart.
func (f *serveFixture) restores(t *testing.T, ref, what string) {
	t.Helper()
	f.restart(t, nil)
	if a := mustCall(t, rootCaller(f.l), "POST", realmSvc+"/Show", `{"realm":"`+ref+`"}`); a.status != http.StatusOK {
		var held []string
		for _, line := range strings.Split(f.log.String(), "\n") {
			if strings.Contains(line, `"msg":"held`) || strings.Contains(line, "cannot be restored") {
				held = append(held, line)
			}
		}
		t.Fatalf("%s; after a restart Show of %s answers %d %s; held: %v", what, ref, a.status, a.body, held)
	}
}
