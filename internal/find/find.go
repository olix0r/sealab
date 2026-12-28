// Package find finds a service of the system for a client of a realm's
// socket: by its path, when the path describes the protocol that the client
// speaks, and by today's name otherwise.
package find

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// Service is a service of the system: its path, today's name, and the
// protocol that a client of it speaks.
type Service struct{ Path, Name, Protocol string }

// The services of the system that a client looks up. Each has a name of today.
var (
	Realm          = Service{"/sys/realm", linker.RealmService, linker.RealmProtocol}
	Task           = Service{"/sys/task", linker.TaskService, linker.TaskProtocol}
	Volume         = Service{"/sys/volume", linker.VolumeService, linker.VolumeProtocol}
	TelemetryWrite = Service{"/telemetry/write", host.TelemetryWriteName, otlp.Protocol}
	TelemetryRead  = Service{"/telemetry/read", host.TelemetryReadName, readapi.Protocol}
)

// System lists them.
var System = []Service{Realm, Task, Volume, TelemetryWrite, TelemetryRead}

// Path returns the path that name is read as: the path of a service of the
// system for today's name of it, and else name with "/" first. Two names of
// one path are equal by it, whichever Linker wrote them.
func Path(name string) string {
	for _, s := range System {
		if s.Is(name) {
			return s.Path
		}
	}
	return URL(name)
}

// Is reports whether name is s: its path, or today's name, each with or
// without "/" first. The Linker names a span by the path with no "/".
func (s Service) Is(name string) bool {
	return URL(name) == s.Path || URL(name) == URL(s.Name)
}

// Today returns today's name of the service of the system at the path name, or
// that name is with "/" first, and name itself when it is neither.
func Today(name string) string {
	for _, s := range System {
		if s.Path == name || URL(s.Name) == name {
			return s.Name
		}
	}
	return name
}

// URL is the path of a request for name, which is a name or a path, and for
// the parts below it.
func URL(name string, below ...string) string {
	return "/" + strings.Join(append([]string{strings.TrimPrefix(name, "/")}, below...), "/")
}

// Cache holds the decision for each service in one run of a command.
type Cache struct {
	mu        sync.Mutex
	decisions map[string]*decision
}

// decision is the name found for one service, or "" before there is one. Its
// lock is held while Find asks, so the lookup of one service waits for no
// lookup of another.
type decision struct {
	mu     sync.Mutex
	name   string
	attach bool
}

// of returns the decision for the service at path.
func (c *Cache) of(path string) *decision {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.decisions == nil {
		c.decisions = map[string]*decision{}
	}
	if c.decisions[path] == nil {
		c.decisions[path] = &decision{}
	}
	return c.decisions[path]
}

// Find returns the name by which to call s: its path when get of the path
// gives a description with the protocol of s, and else today's name. A
// caller that finds today's name by a search does so when Find returns it.
// get sends GET of a path of the socket, and notFound says that its error has
// the code not_found. Any other error is Find's own, and is no decision: the
// next call asks again.
func (c *Cache) Find(s Service, get func(url string) ([]byte, error), notFound func(error) bool) (string, error) {
	found := c.of(s.Path)
	found.mu.Lock()
	defer found.mu.Unlock()
	if found.name != "" {
		return found.name, nil
	}
	name := s.Name
	answer, err := get(s.Path)
	switch {
	case err == nil:
		var d struct {
			Protocol string `json:"protocol"`
			Attach   int    `json:"attach"`
		}
		if err := json.Unmarshal(answer, &d); err != nil {
			return "", fmt.Errorf("the answer to GET %s is no description: %w", s.Path, err)
		}
		if d.Protocol == s.Protocol {
			name, found.attach = s.Path, d.Attach == 1
		}
	case !notFound(err):
		return "", err
	}
	found.name = name
	return name, nil
}

// Attaches reports whether the description of s that Find read says attach: a
// call of its Run can ask for the connection. It is false before Find.
func (c *Cache) Attaches(s Service) bool {
	found := c.of(s.Path)
	found.mu.Lock()
	defer found.mu.Unlock()
	return found.attach
}

type key struct{}

// With gives ctx a cache, which each client of one run of a command shares.
func With(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, &Cache{})
}

// From returns the cache of ctx, or fallback when ctx has none.
func From(ctx context.Context, fallback *Cache) *Cache {
	if c, ok := ctx.Value(key{}).(*Cache); ok {
		return c
	}
	return fallback
}
