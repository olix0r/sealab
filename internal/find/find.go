// Package find names the services that a client of a realm's socket calls,
// each at its path, and says whether a path of the realm describes the protocol
// that the client speaks.
package find

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// Service is a service that a client calls: the path at which it looks, and the
// protocol that it speaks (docs/realm-contract.md, "The names of services").
type Service struct{ Path, Protocol string }

// The services that a client calls.
var (
	Realm          = Service{"/" + linker.RealmService, linker.RealmProtocol}
	Task           = Service{"/" + linker.TaskService, linker.TaskProtocol}
	Volume         = Service{"/" + linker.VolumeService, linker.VolumeProtocol}
	TelemetryWrite = Service{"/s/telemetry", otlp.Protocol}
	TelemetryRead  = Service{"/sys/telemetry/read", readapi.Protocol}
)

// LinkerTelemetryWrite is the path at which the Linker holds the intake of
// telemetry, at which no client looks.
var LinkerTelemetryWrite = Service{"/" + otlp.WriteName, otlp.Protocol}

// Is reports whether name is the path of s, with or without "/" first. The
// Linker names a span by the path with no "/".
func (s Service) Is(name string) bool { return URL(name) == s.Path }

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

// decision is whether the path of one service describes it, or nil before
// that is known. Its lock is held while Serves asks, so the question of one
// service waits for no question of another.
type decision struct {
	mu     sync.Mutex
	serves *bool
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

// Serves reports whether get of the path of s gives a description with the
// protocol of s. get reads the description at a path of the realm, and
// notFound says that its error has the code not_found. Any other error is
// Serves' own, and is no decision: the next call asks again.
func (c *Cache) Serves(s Service, get func(url string) ([]byte, error), notFound func(error) bool) (bool, error) {
	found := c.of(s.Path)
	found.mu.Lock()
	defer found.mu.Unlock()
	if found.serves != nil {
		return *found.serves, nil
	}
	var serves bool
	answer, err := get(s.Path)
	switch {
	case err == nil:
		var d struct {
			Protocol string `json:"protocol"`
		}
		if err := json.Unmarshal(answer, &d); err != nil {
			return false, fmt.Errorf("the answer for %s is no description: %w", s.Path, err)
		}
		serves = d.Protocol == s.Protocol
	case !notFound(err):
		return false, err
	}
	found.serves = &serves
	return serves, nil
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
