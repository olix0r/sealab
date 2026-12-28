package linker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
)

// about is the prose of GET /. Its reader knows HTTP and nothing else.
const about = `This socket serves one realm: a list of services, which its maker can change. ` +
	`GET / gives this answer. In it, "services" holds the description of each service that the realm holds, sorted by name. ` +
	`On the socket of a task, "realm" says where the caller is: the name of the caller's realm, the id of the caller's task, the limits that bind the caller, the names of the volumes that the caller's realm owns, and the attributes of the caller's realm. ` +
	`A service is at a path, such as /model/anthropic, and "service" gives that path. "cut" is true when the list holds the first 256 services alone. ` +
	`GET /<service> gives the description of one service, and GET of a path with more services below it gives "entries": one for each part directly below, each a service with its "protocol", or a "set" with more below. ` +
	`A server that a path leads to can answer with "entries" of its own, and "services" then says "set": true for it: GET of its path gives its "entries". ` +
	`A description lists the service's endpoints. Each endpoint has a name and prose. An endpoint with schemas also has an inputSchema for the body of a call, an outputSchema for the answer, and examples. ` +
	`A call of an endpoint with schemas is POST /<service>/<endpoint> with one JSON object as the body, of at most 1 MiB. An empty body means {}. ` +
	`For example: curl --unix-socket <this socket> -d '{}' http://sealab/<service>/<endpoint>. ` +
	`A call that succeeds answers status 200 with a JSON object. ` +
	`An endpoint without schemas carries another format, which its prose names: its body, its answer and its errors are that format's, and it is called with tooling that speaks that format. Its body and its answer can be streams of any length. ` +
	`An error of this socket is a JSON object with a "code" and a "message", and the message says what is wrong. ` +
	`The codes are: invalid_argument (400), the request is malformed, such as a body that does not fit inputSchema or a method other than GET and POST; ` +
	`not_found (404), the realm holds no such service, or the service has no such endpoint or object; ` +
	`already_exists (409), the object that the call would make exists; ` +
	`internal (500), the service failed; ` +
	`unavailable (503), the service cannot be reached now; ` +
	`unknown (500), a call of a service may have had its effect, and the service cannot tell. ` +
	`A service that this realm does not hold answers not_found, exactly as one that does not exist. ` +
	`An entry of "services" that has an "error" in place of a description is a service that the realm holds whose description could not be read. Ask GET / again later. ` +
	`"volumes", apart from the services, holds the realm's volumes: each a directory on the host's disk that the realm has under "name", and that each task of the realm has at "path", which is /vol/NAME, read-write, or read-only when "mode" is ro. On the host's socket, it holds each source of a volume that the host offers. ` +
	`"images", apart from the services, holds the realm's images, sorted by "image": each a word that a task of the realm gives to Run or Spawn, with the "source" that it leads to. ` +
	`"networks" holds the realm's networks in the same form, sorted by "network": a task of the realm has one of them only when its start gives such a word. ` +
	`"devices" holds the realm's devices in the same form, sorted by "device". On the host's socket, the three hold the words of the root. ` +
	`"tethers" holds the tethers of the realm, sorted by "name": each a path of the realm, with the rules of the tether as "text", "; " between two. On the host's socket, it holds the tethers of the root. A task of the realm whose start gives no network has the realm's tethers: it reaches what they lead to, and nothing else. A task whose start gives a network has that network, and not the tethers.`

const (
	// maxDescription bounds a description that GET / accepts from a
	// service. A description of a few endpoints is a few KiB.
	maxDescription = 256 << 10
	// describeTimeout bounds the wait for all the descriptions of GET /.
	describeTimeout = 5 * time.Second
	// maxDescribing bounds the answers to GET / that one realm builds at
	// once. Each holds a description of each held service, of up to
	// maxDescription bytes, until the client has read it.
	maxDescribing = 4
)

// serveRoot answers GET / as docs/realm-contract.md, "Requests", defines it.
//
// It asks each service that the realm's names reach now for its description
// through the realm's own handler for it, and asks no other service. It builds
// the answer for each request, so that a service that comes back is seen at
// once.
//
// It holds one of the realm's maxDescribing places from the first fetch until
// the client has the answer and every fetch has ended. A GET / that finds no
// place within describeTimeout answers unavailable.
func (m *Realm) serveRoot(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), m.describeTimeout)
	defer cancel()
	var fetches sync.WaitGroup
	if !m.place(ctx) {
		writeError(w, http.StatusServiceUnavailable, service.Unavailable, "the realm is answering other requests for descriptions")
		return
	}
	defer m.free(&fetches)
	names, held, err := m.holds()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, service.Unavailable, err.Error())
		return
	}
	cut := false
	if s, ok := m.lister(); ok {
		names, cut = s.serverPaths(names)
	}
	entries := make([]json.RawMessage, len(names))
	for i, d := range m.describeAll(ctx, r.Context(), &fetches, names, m.targets(names), nil) {
		entries[i] = d.entry
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// about shows paths such as /<service>, and a client reads them as
	// sent.
	enc.SetEscapeHTML(false)
	var self *selfInfo
	if m.self != nil {
		s := m.self()
		self = &s
	}
	var volumes []volumeEntry
	if m.volumes != nil {
		if volumes, err = m.volumes(ctx); err != nil {
			writeError(w, http.StatusServiceUnavailable, service.Unavailable, "the host's volumes cannot be listed now")
			return
		}
	}
	if err := enc.Encode(struct {
		About    string            `json:"about"`
		Realm    *selfInfo         `json:"realm,omitempty"`
		Services []json.RawMessage `json:"services"`
		Cut      bool              `json:"cut,omitempty"`
		Volumes  []volumeEntry     `json:"volumes,omitempty"`
		Images   []imageEntry      `json:"images,omitempty"`
		Networks []networkEntry    `json:"networks,omitempty"`
		Devices  []deviceEntry     `json:"devices,omitempty"`
		Tethers  []tetherEntry     `json:"tethers,omitempty"`
	}{about, self, entries, cut, volumes, shownImages(held), shownNetworks(held), shownDevices(held), shownTethers(held.tethers)}); err != nil {
		writeError(w, http.StatusInternalServerError, service.Internal, "the realm cannot be described")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(buf.Bytes())
}

// serveDescription answers GET /<name> for a held name with the entry that
// GET / gives it: the service's own description, checked, with the name that
// the realm asked for and the protocol that it states. A description that cannot
// be read, or that fails the check, answers unavailable with the reason that
// the entry of GET / gives. It holds one of the realm's places, as GET / does.
//
// For the host's read, token is the server's token and name is the name that
// the realm holds; the answer holds name, and never the token. A server that
// answers with a set gives its entries.
//
// With below, the parts of a path below the server, token is the target of the
// server, and name is the whole path that was asked. An error of the server
// is then its own answer, as at any path below it, such as the answer to GET
// of an endpoint.
func (m *Realm) serveDescription(w http.ResponseWriter, r *http.Request, name, token string, below ...string) {
	ctx, cancel := context.WithTimeout(r.Context(), m.describeTimeout)
	defer cancel()
	var fetches sync.WaitGroup
	if !m.place(ctx) {
		writeError(w, http.StatusServiceUnavailable, service.Unavailable, "the realm is answering other requests for descriptions")
		return
	}
	defer m.free(&fetches)
	targets := []string{token}
	if len(below) == 0 {
		targets = m.targets(targets)
	}
	d := m.describeAll(ctx, r.Context(), &fetches, []string{token}, targets, []string{name}, below...)[0]
	if len(below) > 0 && d.refused.status >= http.StatusBadRequest {
		// Upstream left the end-to-end headers alone in it.
		maps.Copy(w.Header(), d.refused.header)
		w.WriteHeader(d.refused.status)
		w.Write(d.refused.body)
		return
	}
	if d.failure != "" {
		writeError(w, http.StatusServiceUnavailable, service.Unavailable, d.failure)
		return
	}
	if d.set != nil {
		writeEntries(w, d.set)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(append(d.entry, '\n'))
}

// describes reports whether the path that target reaches gives a description or
// a set. name is what its log lines state. It reports true when no place is
// free in time, which says nothing of the path.
func (m *Realm) describes(ctx context.Context, name, target string) bool {
	ctx, cancel := context.WithTimeout(ctx, m.describeTimeout)
	defer cancel()
	var fetches sync.WaitGroup
	if !m.place(ctx) {
		return true
	}
	defer m.free(&fetches)
	return m.describeAll(ctx, ctx, &fetches, []string{target}, []string{target}, []string{name})[0].failure == ""
}

// answersSet reports whether the server of token answers GET of its name with
// a set. name is what its log lines state. It holds one of the realm's places,
// as GET / does.
func (m *Realm) answersSet(r *http.Request, name, token string) bool {
	ctx, cancel := context.WithTimeout(r.Context(), m.describeTimeout)
	defer cancel()
	var fetches sync.WaitGroup
	if !m.place(ctx) {
		return false
	}
	defer m.free(&fetches)
	return m.describeAll(ctx, r.Context(), &fetches, []string{token}, []string{token}, []string{name})[0].set != nil
}

// describeAll returns the entry of each name, in order. targets gives the
// target of each name, as target returns it, and "" for a name that the realm
// does not hold. The caller reads each target once, so that what it records
// for a target is what describeAll fetches. It fetches the
// description of each service that the names reach once, however many names
// reach it, from fetches that run at once, each counted in fetches; each name
// then gets an entry of its own from that one description. shown, when it is
// not nil, gives for each name the name that its entry and its messages
// state, in place of a token. An entry whose
// fetch does not end before ctx ends is an error entry.
//
// below is the path below each target that is asked, for a single server. With
// no below, fetchDescription takes it from the target.
//
// Do not fetch once for each name: a realm may hold many names of one
// service, and each fetch is a connection to that service.
func (m *Realm) describeAll(ctx, logCtx context.Context, fetches *sync.WaitGroup, names, targets, shown []string, below ...string) []described {
	byTarget := map[string]*fetch{}
	for _, target := range targets {
		if target != "" && byTarget[target] == nil {
			f := &fetch{done: make(chan struct{})}
			byTarget[target] = f
			fetches.Go(func() {
				defer close(f.done)
				f.got = m.fetchDescription(ctx, target, below...)
			})
		}
	}
	out := make([]described, len(names))
	for i, name := range names {
		if shown != nil {
			name = shown[i]
		}
		f := byTarget[targets[i]]
		if f == nil {
			out[i] = described{entry: m.unavailable(logCtx, name, gone, false), failure: gone}
			continue
		}
		out[i] = m.await(ctx, logCtx, name, targets[i], f)
		if out[i].failure != "" && m.namedBelow(name) {
			out[i] = described{entry: m.unavailable(logCtx, name, noDescription, isToken(targets[i])), failure: noDescription, refused: out[i].refused}
		}
	}
	return out
}

// noDescription is the message for a name whose right side goes on below a
// server, and whose path gives no description and no set.
const noDescription = "the name leads below a server that gives no description of that path"

// namedBelow reports whether the path that the realm holds as name goes on below
// a server by a right side, and not by what the caller wrote.
func (m *Realm) namedBelow(name string) bool {
	t, ok := m.t.(*realmTable)
	if !ok || isToken(name) {
		return false
	}
	tree := m.held.tree()
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	_, below := t.l.boundBelowLocked(tree, name)
	return below
}

// noServer is the target of a name whose bind is below a server: see
// hiddenLocked. It is a token that leads nowhere, so the entry of the name has
// the error of a server that no task serves.
const noServer = "@"

// target returns the name of the table that the held name reaches, and false
// when the realm does not hold name. A token is its own target: only the
// Linker asks for one, for a description that it reads for the host.
//
// Every call resolves its name anew. Do not keep the target in a held set: a
// service of the host moves into a realm and back while the realms that hold
// its name, and their tasks, stay as they are.
func (m *Realm) target(name string) (string, bool) {
	if isToken(name) {
		return name, true
	}
	r := m.held.tree().route(name)
	if !m.all && len(r.steps) == 0 {
		return "", false
	}
	if t, ok := m.t.(*realmTable); ok {
		t.l.mu.Lock()
		defer t.l.mu.Unlock()
		// A name whose right side goes on below a server keeps its token:
		// fetchDescription asks the path below, and never the server above.
		if _, _, _, hidden := t.l.hiddenLocked(r); hidden {
			return noServer, true
		}
	}
	return r.target(), true
}

// targets returns target of each name, with "" for a name that the realm does
// not hold.
func (m *Realm) targets(names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i], _ = m.target(name)
	}
	return out
}

// protocols returns the protocol of the entry of GET / of each name, in
// order, or "" for an entry with none. A name that is empty is not asked for
// and has none. A name is a name that the realm holds, or the token of a
// server. shown, when it is not nil, gives for each name the name that its
// messages state, as describeAll does. It holds one of the realm's places, as
// GET / does.
//
// A name that leads to a server keeps its protocol while the daemon's live
// task is the same task; see keptOf. A name with no protocol held has none in the
// answer, and the answer waits for no fetch that another answer began.
func (m *Realm) protocols(parent context.Context, names, shown []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(parent, m.describeTimeout)
	defer cancel()
	var fetches sync.WaitGroup
	if !m.place(ctx) {
		return nil, service.Errorf(service.Unavailable, "the realm is answering other requests for descriptions")
	}
	defer m.free(&fetches)
	out := make([]string, len(names))
	var asked, askedShown, targets []string
	var at []int
	// begun holds the fetches that this answer began, by token.
	begun := map[string]*kept{}
	for i, name := range names {
		if name == "" {
			continue
		}
		show := name
		if shown != nil {
			show = shown[i]
		}
		target, ok := m.target(name)
		if ok && isToken(target) {
			protocol, fetch, e := m.keptOf(target)
			if e != nil {
				begun[target] = e
			}
			if !fetch && begun[target] == nil {
				out[i] = protocol
				continue
			}
		}
		asked, askedShown, targets, at = append(asked, name), append(askedShown, show), append(targets, target), append(at, i)
	}
	for j, d := range m.describeAll(ctx, parent, &fetches, asked, targets, askedShown) {
		var e struct {
			Protocol string `json:"protocol"`
		}
		json.Unmarshal(d.entry, &e)
		out[at[j]] = e.Protocol
		if begun[targets[j]] != nil {
			m.keep(targets[j], begun[targets[j]], e.Protocol, d.failure != "")
		}
	}
	return out, nil
}

// kept is what a realm keeps of the description of one server: for the task
// that the daemon had and the name that it served, the protocol that its
// description gave, or the time of a
// fetch that failed, or that a fetch is under way.
type kept struct {
	task     string
	key      serveKey
	protocol string
	have     bool
	failedAt time.Time
	fetching bool
}

// retryDescription is the least time between two fetches of a description
// that failed, for one server.
const retryDescription = 30 * time.Second

// keptOf answers for the token of a server what protocols says of it. It
// returns the protocol that the realm keeps, with fetch false, when the daemon's
// live task is the task of that protocol and the token still leads to the same
// name of it. It returns fetch false and no
// protocol when a fetch is under way, or when a fetch of the task failed less
// than retryDescription ago. Otherwise it records a fetch under way and
// returns it as e, for keep, and fetch true.
//
// Do not fetch on each Show: a server that is starting or hangs holds each
// Show of its realm for describeTimeout.
func (m *Realm) keptOf(token string) (protocol string, fetch bool, e *kept) {
	var task string
	var key serveKey
	if t, ok := m.t.(*realmTable); ok {
		task, key = t.l.servingTask(token)
	}
	m.keptMu.Lock()
	defer m.keptMu.Unlock()
	if m.kept == nil {
		m.kept = map[string]*kept{}
	}
	if k := m.kept[token]; k != nil && k.task == task && k.key == key {
		switch {
		case k.have:
			return k.protocol, false, nil
		case k.fetching, m.clock.Now().Sub(k.failedAt) < retryDescription:
			return "", false, nil
		}
	}
	e = &kept{task: task, key: key, fetching: true}
	m.kept[token] = e
	return "", true, e
}

// keep records the end of the fetch e of token, unless a later fetch took its
// place.
func (m *Realm) keep(token string, e *kept, protocol string, failed bool) {
	m.keptMu.Lock()
	defer m.keptMu.Unlock()
	if m.kept[token] != e {
		return
	}
	e.fetching = false
	if failed {
		e.failedAt = m.clock.Now()
		return
	}
	e.protocol, e.have = protocol, true
}

// place takes one of the realm's maxDescribing places for an answer that
// reads descriptions, and reports false when none is free before ctx ends.
func (m *Realm) place(ctx context.Context) bool {
	select {
	case m.describing <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// free gives back a place once every fetch of fetches has ended. A fetch can
// outlive the answer when its handler ignores the timeout. It keeps the place
// until it ends, so that request after request cannot pile up fetches.
func (m *Realm) free(fetches *sync.WaitGroup) {
	go func() {
		fetches.Wait()
		<-m.describing
	}()
}

// fetch is one fetch of a description. The fetch owns got until it closes
// done, so a handler that outlives the timeout writes nothing that a reader
// reads.
type fetch struct {
	done chan struct{}
	got  fetched
}

// await returns the entry of name, which reaches target, from f, or an error
// entry when ctx ends first. A result that is also ready wins over the
// timeout.
func (m *Realm) await(ctx, logCtx context.Context, name, target string, f *fetch) described {
	server := isToken(target)
	select {
	case <-f.done:
	case <-ctx.Done():
		select {
		case <-f.done:
		default:
			return described{entry: m.unavailable(logCtx, name, slowDescription, server), failure: slowDescription}
		}
	}
	if f.got.down {
		message := "the program that serves " + name + " does not answer"
		return described{entry: m.unavailable(logCtx, name, message, server), failure: message}
	}
	if f.got.failure != "" {
		return described{entry: m.unavailable(logCtx, name, f.got.failure, server), failure: f.got.failure, refused: f.got}
	}
	// A server names its served name, which is not the token that the
	// realm holds. A token that the Linker asked for is never the name of
	// the entry. A description of a path below a service of the host does not
	// name that service, as one of a server does not.
	own, as := target, name
	below := server || f.got.asked > 1
	if below {
		own = f.got.served
	}
	// No task serves a path below a service of the host.
	server = below && !f.got.ofHost
	if isToken(name) {
		as = own
	}
	var entry json.RawMessage
	var set []setEntry
	var err error
	if below && isSet(f.got.body) {
		if set, err = checkSet("/"+as, f.got.asked, f.got.body); err == nil {
			entry, err = json.Marshal(setEntry{Service: "/" + as, Server: server, Set: true})
		}
	} else {
		entry, err = checkDescription(own, "/"+as, f.got.body, below, server)
	}
	if err != nil {
		message := "the service's description does not follow the contract: " + err.Error()
		return described{entry: m.unavailable(logCtx, name, message, server), failure: message}
	}
	return described{entry: entry, set: set}
}

const slowDescription = "the service did not give its description in time"

// described is the entry of GET / of one held name, and the reason of an
// error entry, which is empty for a description and for a set.
type described struct {
	entry   json.RawMessage
	failure string
	// set holds the entries of a server that answers with a set, and is nil
	// otherwise.
	set []setEntry
	// refused is the fetch that gave no body to read.
	refused fetched
}

// fetched is what a fetch of a description got: the body, or the reason
// that the body cannot be read.
type fetched struct {
	body    []byte
	failure string
	// down says that no program serves the service's socket. The entry of
	// each name then says so under that name.
	down bool
	// served is the name that a server serves, for a fetch from a server, and
	// the name of a service of the host for a fetch below it.
	served string
	// asked counts the parts of the path that the server was asked: its
	// name and each part below it.
	asked int
	// ofHost says that the path is below a service of the host.
	ofHost bool
	// status and header are those of an answer whose status is not 200, and
	// body is then its body.
	status int
	header http.Header
}

// fetchDescription asks the service target of the table for its description,
// by the service's own name, or for a server the path below of it. The caller
// checks the body for each name that reaches target, with checkDescription or
// checkSet.
func (m *Realm) fetchDescription(ctx context.Context, target string, below ...string) (f fetched) {
	var h http.Handler
	if t, ok := m.t.(*realmTable); ok && isToken(target) {
		// The Linker asks for a token, whichever table this is.
		t.l.noteHidden(target)
		call, at := t.l.leadToken(target, t.from)
		if call != nil {
			h = call
		}
		// The parts of a right side below the server.
		if len(below) == 0 {
			below = at.rest
		}
	} else {
		// The target of a service of the host that a right side goes on below
		// holds the path below it. The version service's table name has a
		// "/" of its own.
		if name, rest, ok := strings.Cut(target, "/"); ok && len(below) == 0 && !ofSystem(target) {
			target, below = name, strings.Split(rest, "/")
		}
		h = m.t.lookup(target)
	}
	if h == nil {
		if isToken(target) {
			return fetched{failure: goneServer}
		}
		return fetched{failure: gone}
	}
	if call, ok := h.(*serverCall); ok {
		defer func() { f.served, f.asked = call.key.name, 1+len(below) }()
	} else if len(below) > 0 {
		defer func() { f.served, f.asked, f.ofHost = target, 1+len(below), true }()
	}
	rec := &capture{header: http.Header{}}
	defer func() {
		// Upstream aborts with http.ErrAbortHandler when it cannot copy an
		// answer, such as one that passes maxDescription. Here no server
		// recovers it, and an unrecovered panic would end the Linker.
		if v := recover(); v != nil {
			if v != http.ErrAbortHandler {
				// The log line carries the served name for a server, and never the token.
				attrs := []any{slog.String("realm", m.name), slog.String("host_service", target), slog.Any("panic", v)}
				if call, ok := h.(*serverCall); ok {
					attrs = []any{slog.String("realm", m.name), slog.String("served", call.key.name), slog.Any("panic", v)}
				}
				m.log.Error("a description panicked", attrs...)
			}
			f = fetched{failure: "the service's description cannot be read"}
			if rec.tooLarge {
				f.failure = tooLarge
			}
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+upstreamHost+"/"+target, nil)
	if err != nil {
		return fetched{failure: "the service's description cannot be read"}
	}
	// A part below can hold a "#", which in the string of a URL starts a
	// fragment.
	req.URL.Path = "/" + strings.Join(append([]string{target}, below...), "/")
	req.URL.RawPath = req.URL.Path
	req.Header.Set(service.ScopeHeader, m.path.String())
	h.ServeHTTP(rec, req)
	switch {
	case rec.tooLarge:
		return fetched{failure: tooLarge}
	case rec.down:
		return fetched{failure: "its program does not answer", down: true}
	case rec.status != http.StatusOK:
		return fetched{failure: fmt.Sprintf("the request for its description answered status %d", rec.status),
			status: rec.status, header: rec.header, body: rec.body.Bytes()}
	}
	return fetched{body: rec.body.Bytes()}
}

var tooLarge = fmt.Sprintf("the service's description is larger than %d bytes", maxDescription)

// goneServer is the message for a served or an inward name that no live daemon and no live task serves.
const goneServer = "no task serves this name now"

// gone is the message for a name that the realm holds and that no service of
// the host has now. The realm keeps the name: the service may come back.
const gone = "the host has no service of this name now"

// unavailable returns the entry of a service whose description cannot be
// read, and logs why. message is the Linker's own text, and never the
// service's. The entry has no protocol: a protocol is the service's own
// word, and the service did not give it.
func (m *Realm) unavailable(ctx context.Context, name, message string, server bool) json.RawMessage {
	// A server is a task, and its failure to describe is no fault of the
	// host's.
	level, logged := slog.LevelWarn, name
	if server {
		level = slog.LevelDebug
	}
	if isToken(name) {
		// The log holds no token.
		logged = ""
	}
	m.log.LogAttrs(ctx, level, "no description",
		slog.String("realm", m.name), slog.String("service", logged), slog.String("reason", message))
	entry, _ := json.Marshal(struct {
		Service string        `json:"service"`
		Error   service.Error `json:"error"`
	}{"/" + name, service.Error{Code: service.Unavailable, Message: message}})
	return entry
}

// The members of a description, as docs/realm-contract.md, "Descriptions",
// lists them. An endpoint without schemas has neither schema and no
// examples, and is encoded with name and description alone.
type (
	describedService struct {
		Service     string              `json:"service"`
		Protocol    json.RawMessage     `json:"protocol"`
		FirstLine   json.RawMessage     `json:"first_line"`
		Attach      json.RawMessage     `json:"attach"`
		Description string              `json:"description"`
		Endpoints   []describedEndpoint `json:"endpoints"`
	}
	describedEndpoint struct {
		Name         string              `json:"name"`
		Description  string              `json:"description"`
		InputSchema  json.RawMessage     `json:"inputSchema,omitempty"`
		OutputSchema json.RawMessage     `json:"outputSchema,omitempty"`
		Examples     *[]describedExample `json:"examples,omitempty"`
	}
	describedExample struct {
		Input  json.RawMessage `json:"input"`
		Output json.RawMessage `json:"output"`
	}
	// listedService is the entry of GET / of a description that passed
	// checkDescription.
	listedService struct {
		Service     string              `json:"service"`
		Protocol    string              `json:"protocol,omitempty"`
		FirstLine   json.RawMessage     `json:"first_line,omitempty"`
		Attach      json.RawMessage     `json:"attach,omitempty"`
		Server      bool                `json:"server,omitempty"`
		Description string              `json:"description"`
		Endpoints   []describedEndpoint `json:"endpoints"`
	}
)

// checkDescription checks that body is a description of the service own and
// returns the entry of GET /, encoded afresh, with the name as in place of
// own. own is the service's own name, and as the name that the realm holds it
// under.
//
// A service may state its protocol, and the entry carries it. The check takes
// the protocol of any service when it is a reference by host.ValidProtocol,
// and refuses a description whose protocol is not one. It holds no service to
// a value: a protocol says what a service speaks, so that a client can find
// it, and grants no right to call. The protocol of a server is what its
// task states, and the entry says "server": true to mark that a task serves
// the name.
//
// A service may state first_line, as the number 1 alone: see saysFirstLine.
// The entry carries it, and the caller of a description does nothing with it.
// A service may state attach, as the number 1 alone, and the entry carries it:
// a caller of the task service's Run reads it (handoff.go).
//
// A server can be the socket of another realm, such as that of another host,
// whose service and server speak of its own side. The check reads neither
// from a description below, that of a server or of a path below a service of
// the host: the caller of checkDescription states both.
//
// The entry sits in the realm's answer beside the entries of other services,
// so a service must not be able to speak for another or for the Linker. The
// check therefore refuses a body that a client could read two ways: one that
// is not exactly one JSON object, that repeats a member name in any object, or
// that has a member the contract does not list, or one in another case. The
// service member of a service of the host must equal own byte for byte: a
// service names itself, and only the Linker knows the name that a realm gives
// it. An endpoint has exactly one of
// two sets of members: name, description, inputSchema, outputSchema and
// examples, or name and description alone, for an endpoint in another format.
// What passes is the service's own description, and the schemas and examples
// within it pass as the service wrote them. The prose must be text; what it
// says is the service's own statement, and the Linker does not vouch for it.
func checkDescription(own, as string, body []byte, below, server bool) (json.RawMessage, error) {
	var d describedService
	// The outer members shadow those of describedService, which stays empty.
	var claimed struct {
		Service json.RawMessage `json:"service"`
		Server  json.RawMessage `json:"server"`
		describedService
	}
	into := any(&d)
	if below {
		into = &claimed
	}
	if err := service.Decode(body, into); err != nil {
		return nil, errors.New("it is not a JSON object with exactly the members of a description")
	}
	if below {
		d = claimed.describedService
	}
	// Decode tells an absent member from a null one for no member, so the
	// members of the description and of each endpoint are read again by
	// name.
	var members struct {
		Description json.RawMessage              `json:"description"`
		Endpoints   []map[string]json.RawMessage `json:"endpoints"`
	}
	if err := json.Unmarshal(body, &members); err != nil || len(members.Endpoints) != len(d.Endpoints) {
		return nil, errors.New("it is not a JSON object with exactly the members of a description")
	}
	if !below && d.Service != own {
		return nil, errors.New("it names another service")
	}
	protocol := ""
	if d.Protocol != nil {
		if json.Unmarshal(d.Protocol, &protocol) != nil || !host.ValidProtocol(protocol) {
			return nil, errors.New("its protocol is not a protocol: an owner, a name and a version, such as anthropic.com/messages/v1")
		}
	}
	if d.FirstLine != nil && !saysFirstLine(d.FirstLine) {
		return nil, errors.New("its first_line is not the number 1")
	}
	if d.Attach != nil && string(d.Attach) != "1" {
		return nil, errors.New("its attach is not the number 1")
	}
	if !isText(members.Description) {
		return nil, errors.New("it has no description")
	}
	if d.Endpoints == nil {
		return nil, errors.New("it has no list of endpoints")
	}
	for i, e := range d.Endpoints {
		has := members.Endpoints[i]
		if !isText(has["description"]) {
			return nil, errors.New("an endpoint has no description")
		}
		if !validPart(e.Name) {
			return nil, errors.New("an endpoint name is not a name")
		}
		_, in := has["inputSchema"]
		_, out := has["outputSchema"]
		_, examples := has["examples"]
		switch {
		case !in && !out && !examples:
			// An endpoint in another format.
			continue
		case !in && !out:
			return nil, errors.New("an endpoint without schemas has examples")
		case !in || !out:
			return nil, errors.New("an endpoint has one schema of the two")
		}
		switch {
		case !isObject(e.InputSchema, true):
			return nil, errors.New("an inputSchema is not an object with \"type\": \"object\"")
		case !isObject(e.OutputSchema, false):
			return nil, errors.New("an outputSchema is not an object")
		case e.Examples == nil:
			return nil, errors.New("an endpoint has no list of examples")
		}
		for _, x := range *e.Examples {
			if x.Input == nil || x.Output == nil {
				return nil, errors.New("an example lacks an input or an output")
			}
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(listedService{Service: as, Protocol: protocol, FirstLine: d.FirstLine, Attach: d.Attach, Server: server, Description: d.Description, Endpoints: d.Endpoints}); err != nil {
		return nil, errors.New("it cannot be encoded")
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// saysFirstLine reports whether raw, the member first_line of a description,
// says that the service reads the first line of a connection: it is the number
// 1, written so.
func saysFirstLine(raw json.RawMessage) bool { return string(raw) == "1" }

// isText reports whether raw is a JSON string. An absent member and a null
// one are not: Decode leaves both as "", and a description is required.
func isText(raw json.RawMessage) bool {
	var s *string
	return json.Unmarshal(raw, &s) == nil && s != nil
}

// isObject reports whether raw is a JSON object, and, when typed, whether its
// member "type" is "object".
func isObject(raw json.RawMessage, typed bool) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return false
	}
	return !typed || string(m["type"]) == `"object"`
}

// capture keeps the answer of a handler, up to maxDescription bytes.
type capture struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	tooLarge bool
	// down says that the Linker could not connect to the service: no
	// program serves its socket.
	down bool
}

// serviceDown is what the forwarder calls when it cannot connect to the
// service; see upstream.ServeHTTP.
func (c *capture) serviceDown() { c.down = true }

var errTooLarge = errors.New("the description is too large")

func (c *capture) Header() http.Header { return c.header }

func (c *capture) WriteHeader(status int) {
	informational := status >= 100 && status < 200 && status != http.StatusSwitchingProtocols
	if c.status == 0 && !informational {
		c.status = status
	}
}

// Write refuses a byte past maxDescription. Upstream then stops reading
// from the service.
func (c *capture) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if c.body.Len()+len(b) > maxDescription {
		c.tooLarge = true
		return 0, errTooLarge
	}
	return c.body.Write(b)
}

// Flush lets Upstream flush, which it does after each write.
func (c *capture) Flush() {}
