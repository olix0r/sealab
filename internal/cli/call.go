package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find"
)

// The system's services. The verbs of realm, task and volume are a plain
// mapping of their endpoints, but for realm apply: docs/realm-contract.md, "The
// system's services".
var (
	realmService  = find.Realm.Name
	taskService   = find.Task.Name
	volumeService = find.Volume.Name
)

// allows identifies the system services whose calls depend on the caller.
var allows = map[string]string{
	realmService:  "it lets the tasks of a realm make realms below it, and see, bind and remove them",
	taskService:   "it lets the tasks of a realm run tasks in it and see them",
	volumeService: "it lets the tasks of a realm make, show and remove the volumes that the realm owns",
}

// client is one command of the command line, on one realm socket.
type client struct {
	ctx            context.Context
	cmd            *command
	verb           string
	json           bool
	stdin          io.Reader
	stdout, stderr io.Writer
	getenv         Getenv

	sock string
	root *rootInfo
	// cache is the decisions of system, when ctx carries none.
	cache *find.Cache
}

// system returns the name by which the command calls name: for today's name
// of a service of the system, what find.Cache.Find gives, and any other name
// itself.
func (c *client) system(name string) (string, error) {
	for _, s := range find.System {
		if find.URL(s.Name) == find.URL(name) {
			if c.cache == nil {
				c.cache = &find.Cache{}
			}
			return find.From(c.ctx, c.cache).Find(s, c.get, func(err error) bool { return isCode(err, "not_found") })
		}
	}
	return name, nil
}

// rootInfo is the answer to GET /: where the caller is, and what it holds.
type rootInfo struct {
	About    string         `json:"about"`
	Realm    *selfInfo      `json:"realm"`
	Services []*description `json:"services"`
	Volumes  []volumeOut    `json:"volumes"`
	Images   []imageOut     `json:"images"`
	Networks []networkOut   `json:"networks"`
	Devices  []deviceOut    `json:"devices"`

	raw []byte
}

// selfInfo is the member realm of GET /, which only a task's socket has.
type selfInfo struct {
	Name         string   `json:"name"`
	Task         string   `json:"task"`
	MemoryMax    uint64   `json:"memory_max"`
	ProcessesMax uint64   `json:"processes_max"`
	CPUMax       uint64   `json:"cpu_max"`
	Owned        []string `json:"owned"`
	// Attrs are the attributes of the caller's realm.
	Attrs map[string]string `json:"attrs"`
}

func (r *rootInfo) names() []string {
	var n []string
	for _, s := range r.Services {
		n = append(n, s.Service)
	}
	return n
}

// samePath reports whether a and b name one path: a name alone is the path of
// that one part, and today's name of a service of the system is its path.
func samePath(a, b string) bool { return find.Path(a) == find.Path(b) }

// reach is what the caller's realm can lend: the paths that it holds, and
// those of them that are sets.
type reach struct{ names, sets []string }

// holds reports whether r can lend the path source: it holds the path or a
// path below it, or the path is below one of its sets.
func (r reach) holds(source string) bool {
	return slices.ContainsFunc(r.names, func(name string) bool {
		return samePath(name, source) || isBelow(name, source)
	}) || slices.ContainsFunc(r.sets, func(set string) bool { return isBelow(source, set) })
}

// isBelow reports whether the path of a is below the path of b.
func isBelow(a, b string) bool { return strings.HasPrefix(find.Path(a), find.Path(b)+"/") }

// reachOf returns what the caller's realm, which GET / describes as here, can
// lend of the paths sources. It asks only for a source that no server of here
// is at or below: a bind with no server yet is no entry of GET /, and a path
// below a set is in no listing.
func (c *client) reachOf(here *rootInfo, sources []string) (reach, error) {
	out := reach{names: here.names()}
	var ask []string
	for _, source := range sources {
		if !isLocal(source) && !out.holds(source) {
			ask = append(ask, source)
		}
	}
	if len(ask) == 0 {
		return out, nil
	}
	var own realmOut
	if _, err := c.call(realmService, "Show", struct{}{}, &own); err != nil {
		return out, err
	}
	for _, s := range own.Services {
		out.names = append(out.names, s.Name)
		if !slices.ContainsFunc(ask, func(source string) bool { return isBelow(source, s.Name) }) {
			continue
		}
		// A server, and a path that does not answer, is no set. No bind goes
		// below a server, one that answers with a set neither.
		if e := here.entry(s.Name); e != nil && e.Server {
			continue
		}
		if d, err := c.describe(s.Name); err == nil && d.Entries != nil {
			out.sets = append(out.sets, s.Name)
		}
	}
	return out, nil
}

func (r *rootInfo) holds(name string) bool { return r.entry(name) != nil }

// entry returns the entry of GET / for name, or nil.
func (r *rootInfo) entry(name string) *description {
	for _, s := range r.Services {
		if samePath(s.Service, name) {
			return s
		}
	}
	return nil
}

// socket returns the realm's socket.
func (c *client) socket() (string, error) {
	if c.sock == "" {
		s, err := socketPath(c.getenv)
		if err != nil {
			return "", err
		}
		c.sock = s
	}
	return c.sock, nil
}

// here reads GET / once.
func (c *client) here() (*rootInfo, error) {
	if c.root != nil {
		return c.root, nil
	}
	b, err := c.get("/")
	if err != nil {
		return nil, err
	}
	var r rootInfo
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, failf("internal", "the answer to GET / is not the description of a realm: %v", err)
	}
	r.raw = b
	c.root = &r
	return c.root, nil
}

// onHost reports whether the caller is the host, whose socket has no member
// realm in GET /.
func (c *client) onHost() (bool, error) {
	r, err := c.here()
	if err != nil {
		return false, err
	}
	return r.Realm == nil, nil
}

func (c *client) get(path string) ([]byte, error) {
	sock, err := c.socket()
	if err != nil {
		return nil, err
	}
	return doContext(c.ctx, 0, sock, http.MethodGet, path, nil)
}

// call calls an endpoint of one of the system's services with in as its body,
// and decodes the answer into out when out is not nil. It returns the answer
// as it came. A not_found from a realm that does not hold svc is the refusal
// that names what the realm lacks.
func (c *client) call(svc, endpoint string, in, out any) ([]byte, error) {
	return c.callFor(0, svc, endpoint, in, out)
}

// callFor is call with a timeout for the whole request, for a call that the
// service holds.
func (c *client) callFor(timeout time.Duration, svc, endpoint string, in, out any) ([]byte, error) {
	sock, err := c.socket()
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	svc, err = c.system(svc)
	if err != nil {
		return nil, err
	}
	b, err := doContext(c.ctx, timeout, sock, http.MethodPost, find.URL(svc, endpoint), body)
	if isCode(err, "not_found") {
		if lack := c.lacks(svc); lack != nil {
			return nil, lack
		}
	}
	if err != nil {
		return nil, err
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return nil, failf("internal", "the answer of %s/%s is not what it describes: %v", svc, endpoint, err)
		}
	}
	return b, nil
}

// named is the form of name that system finds, and name itself when system
// cannot tell. A message for a person names a service by it.
func (c *client) named(name string) string {
	if found, err := c.system(name); err == nil {
		return found
	}
	return name
}

// holds reports whether the caller, whose GET / is r, holds the service of the
// system with today's name. A path that system finds is held.
func (c *client) holds(r *rootInfo, name string) bool {
	found := c.named(name)
	return found != name || r.holds(name)
}

// lacks returns the refusal of a realm that does not hold svc, one of the
// system's services, or nil when the caller holds it or cannot tell. It names
// the realm and the service.
func (c *client) lacks(svc string) error {
	if allows[svc] == "" {
		return nil
	}
	r, err := c.here()
	if err != nil || r.Realm == nil || r.holds(svc) {
		return nil
	}
	if r.Realm.Name == "" {
		return failf("not_found", "the caller's realm does not hold %s", find.Path(svc))
	}
	return failf("not_found", "realm %s does not hold %s", r.Realm.Name, find.Path(svc))
}

// print prints an answer: as it came with --json, and else by render.
func (c *client) print(answer []byte, render func(io.Writer) error) error {
	if c.json {
		return c.write(printRaw(c.stdout, answer))
	}
	return c.write(render(c.out()))
}

// write turns a failed write to standard output into the command's error: a
// closed pipe exits 141, as a shell reports SIGPIPE, and says nothing.
func (c *client) write(err error) error {
	return c.writeTo("standard output", err)
}

// writeTo is write for a copy to the destination that what names.
func (c *client) writeTo(what string, err error) error {
	if err == nil {
		return nil
	}
	if isBrokenPipe(err) {
		return &exitError{code: 141}
	}
	return failf("internal", "%s: %v", what, err)
}
