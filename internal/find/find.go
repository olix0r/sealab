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

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// Service is a service that a client calls: the path at which it looks, today's
// name when the Linker reads one as that path, and the protocol that it speaks
// (docs/realm-contract.md, "The names of services").
type Service struct{ Path, Name, Protocol string }

// The services that a client calls.
var (
	Realm          = Service{"/sys/realm", linker.RealmService, linker.RealmProtocol}
	Task           = Service{"/sys/task", linker.TaskService, linker.TaskProtocol}
	Volume         = Service{"/sys/volume", linker.VolumeService, linker.VolumeProtocol}
	TelemetryWrite = Service{Path: "/s/telemetry", Protocol: otlp.Protocol}
	TelemetryRead  = Service{Path: "/sys/telemetry/read", Protocol: readapi.Protocol}
)

// The Linker reads the names of today of telemetry as the paths below
// /telemetry, at which no client looks.
var (
	LinkerTelemetryWrite = Service{"/" + otlp.WriteName, host.TelemetryWriteName, otlp.Protocol}
	linkerTelemetryRead  = Service{"/" + otlp.ReadName, host.TelemetryReadName, readapi.Protocol}
)

// System lists the paths that the Linker reads a name of today as.
var System = []Service{Realm, Task, Volume, LinkerTelemetryWrite, linkerTelemetryRead}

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

// Is reports whether name is s: its path, or today's name when s has one, each
// with or without "/" first. The Linker names a span by the path with no "/".
func (s Service) Is(name string) bool {
	return URL(name) == s.Path || s.Name != "" && URL(name) == URL(s.Name)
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
