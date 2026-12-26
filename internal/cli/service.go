package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/printable"
	"tangled.org/olix0r.net/sealab/service"
)

// The verbs of service are the generic layer: they know no service, and
// render what a realm's socket describes and send what that description asks
// for.

func serviceVerbs() []*verb {
	return []*verb{
		{command{noun: "service", verb: "list"}, serviceListHelp, serviceList},
		{command{noun: "service", verb: "describe"}, serviceDescribeHelp, serviceDescribe},
		{command{noun: "service", verb: "call"}, serviceCallHelp, serviceCall},
	}
}

// splitTarget splits SERVICE or SERVICE/ENDPOINT. SERVICE is a name, or a
// path, which starts with "/". The last part of a path of two or more parts is
// given as the endpoint: a path alone can name a service too, which
// serviceDescribe tells apart.
func splitTarget(arg string) (service, endpoint string, hasEndpoint bool, err error) {
	if below, isPath := strings.CutPrefix(arg, "/"); isPath {
		if slices.Contains(strings.Split(below, "/"), "") {
			return "", "", false, usagef("%q is not SERVICE or SERVICE/ENDPOINT", arg)
		}
		if i := strings.LastIndex(arg, "/"); i > 0 {
			return arg[:i], arg[i+1:], true, nil
		}
		return arg, "", false, nil
	}
	service, endpoint, hasEndpoint = strings.Cut(arg, "/")
	if service == "" || (hasEndpoint && endpoint == "") || strings.Contains(endpoint, "/") {
		return "", "", false, usagef("%q is not SERVICE or SERVICE/ENDPOINT", arg)
	}
	return service, endpoint, hasEndpoint, nil
}

// heldBy returns the descriptions of the names that a realm holds: of the
// caller's own realm, or with realm of a realm that the caller made, each
// under the realm's own name. paths is what stands before a path of that
// realm in a request of the host, and "" for a caller that reads no path of it.
// A realm's name leads to a name of the caller's, whose description the caller
// reads. A name that leads to no service of the host has a server or is a set:
// the host reads it by its path, and a task reads nothing for it.
func (c *client) heldBy(realm string) (out []*description, paths string, err error) {
	if realm == "" {
		r, err := c.here()
		if err != nil {
			return nil, "", err
		}
		return r.Services, "", nil
	}
	var shown realmOut
	if _, err := c.call(realmService, "Show", map[string]string{"realm": realm}, &shown); err != nil {
		return nil, "", err
	}
	r, err := c.here()
	if err != nil {
		return nil, "", err
	}
	if r.Realm == nil {
		paths = "@" + shown.ID + ":"
	}
	out = []*description{}
	for _, n := range shown.Services {
		if n.To == "" && r.Realm != nil {
			out = append(out, &description{Service: n.Name, Source: n.Source, notRead: true})
			continue
		}
		// own is the realm's own path of the name, which the host alone reads.
		own := ""
		if paths != "" {
			own = paths + strings.TrimPrefix(n.Name, "/")
		}
		var d *description
		var err error
		if n.To == "" {
			d, err = c.describe(own)
		} else {
			d, err = c.describeRight(realm, n.To, own)
		}
		if err != nil {
			e := &apiError{Code: "unavailable", Message: err.Error()}
			if ae, ok := err.(*apiError); ok {
				e = ae
			}
			d = &description{Error: e}
		}
		d.Service, d.Source, d.served = n.Name, n.Source, n.To == ""
		out = append(out, d)
	}
	return out, paths, nil
}

// describeRight reads GET of to, the right side of a name of the realm. own is
// the realm's own path of the name, for the host, and "" for any other caller.
//
// A right side that goes on below a service of the host can hold a part that is
// no endpoint name, and a caller that writes such a part as a path gets
// not_found. No caller reads a path of the realm there either, so the
// description is not read: the not_found is the Linker's, and says nothing of
// the service (see unwritable).
func (c *client) describeRight(realm, to, own string) (*description, error) {
	d, err := c.describe(to)
	if isCode(err, "not_found") && own == "" && realm != "" && c.unwritable(to) {
		return &description{notRead: true}, nil
	}
	return d, err
}

// unwritable reports whether to goes on below a service of the host with a part
// that no caller can write there: the longest path above to that answers is the
// description of such a service, and the part of to after it is no endpoint
// name. A right side that leads above the maker shows its service in no other
// way, as Explain ends there.
func (c *client) unwritable(to string) bool {
	parts := strings.Split(strings.TrimPrefix(to, "/"), "/")
	for i := len(parts) - 1; i > 0; i-- {
		d, err := c.describe("/" + strings.Join(parts[:i], "/"))
		if isCode(err, "not_found") {
			continue
		}
		return err == nil && d.Endpoints != nil && !d.Server && !service.ValidNamePart(parts[i])
	}
	return false
}

// describe reads GET /SERVICE.
func (c *client) describe(svc string) (*description, error) {
	b, err := c.get(find.URL(svc))
	if err != nil {
		return nil, err
	}
	var d description
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, failf("internal", "the description of %s cannot be decoded: %v", svc, err)
	}
	d.raw = b
	return &d, nil
}

func serviceList(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	if len(a.pos) > 0 {
		return usagef("\"sealab service list\" takes no argument")
	}
	held, _, err := c.heldBy(a.realm)
	if err != nil {
		return err
	}
	if c.json {
		if a.realm == "" {
			return c.write(printRaw(c.stdout, c.root.raw))
		}
		b, _ := json.Marshal(struct {
			Services []*description `json:"services"`
		}{held})
		return c.write(printRaw(c.stdout, b))
	}
	var b strings.Builder
	var rows [][]string
	for _, s := range held {
		switch {
		case s.notRead:
			text := "not read"
			if s.Source != "" {
				text += " (" + s.Source + ")"
			}
			rows = append(rows, []string{s.Service, text, "-"})
			continue
		case s.Error != nil:
			rows = append(rows, []string{s.Service, "does not answer: " + printable.Line(oneLine(s.Error.Message)), "-"})
			continue
		case s.Entries != nil || s.Set:
			rows = append(rows, []string{s.Service, "a set", "-"})
			continue
		}
		rows = append(rows, []string{s.Service, dash(s.Protocol), dash(strings.Join(endpointNames(s), ", "))})
	}
	table(&b, c.out().columns, []string{"SERVICE", "PROTOCOL", "ENDPOINTS"}, rows)
	return c.write(printRaw(c.stdout, []byte(b.String())))
}

func endpointNames(d *description) []string {
	var names []string
	for _, ep := range d.Endpoints {
		names = append(names, ep.Name)
	}
	return names
}

func realmFlag(realm string) string {
	if realm == "" {
		return ""
	}
	return "--realm " + printable.Quote(realm) + " "
}

// serviceOf returns the description of svc: of the caller's own name, or
// with realm of the realm's name. With realm, the host reads a path below or
// above a held name too: a path below a set, or a set of binds. Any other name
// that is not held is a refusal that says what is held.
func (c *client) serviceOf(svc, realm string) (*description, error) {
	if realm != "" {
		held, paths, err := c.heldBy(realm)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, d := range held {
			if samePath(d.Service, svc) {
				if d.notRead {
					return nil, leadsToNoService(svc, realm, d.Source)
				}
				if d.Error != nil {
					return nil, failf(d.Error.Code, "%s of the realm %s does not answer: %s", svc, realm, d.Error.Message)
				}
				return d, nil
			}
			names = append(names, d.Service)
		}
		// A path below a set, or above a bind, is no name that the realm
		// holds. The host reads it.
		if paths != "" && slices.ContainsFunc(names, func(name string) bool { return meets(svc, name) }) {
			path := "/" + strings.TrimPrefix(svc, "/")
			d, err := c.describe(paths + path[1:])
			switch {
			case err == nil:
				d.Service, d.served = path, true
				return d, nil
			case !isCode(err, "not_found"):
				return nil, err
			}
			// A set lists a path that the host reads no description of: a
			// service of the host that a realm holds from above, or a path
			// that the server of the set does not have.
			if i := strings.LastIndex(path, "/"); i > 0 {
				set, serr := c.describe(paths + path[1:i])
				if serr == nil && slices.ContainsFunc(set.Entries, func(e *description) bool { return e.Service == path }) {
					var way explainOut
					if _, xerr := c.call(realmService, "Explain", map[string]string{"realm": realm, "path": path}, &way); xerr == nil {
						if by := cmp.Or(way.Daemon, way.Task); by != "" {
							kind := "daemon"
							if way.Task != "" {
								kind = "task"
							}
							var e *apiError
							errors.As(err, &e)
							return nil, failf("not_found", "%s of the realm %s leads to the server of the %s %s, which answers not_found: %s", path, realm, kind, by, e.Message)
						}
					}
					return nil, usagef("%s of the realm %s leads to a service of the host that --realm does not read: run the command in a task of the realm", path, realm)
				}
			}
		}
		return nil, failf("not_found", "the realm %s holds no name %s; it holds %s", realm, svc, orNothing(names))
	}
	d, err := c.describe(svc)
	if isCode(err, "not_found") {
		if lack := c.lacks(svc); lack != nil {
			return nil, lack
		}
		// A path below a set is the set's to lack. A name that the set lists
		// has the answer of its server.
		if i := strings.LastIndex(svc, "/"); i > 0 {
			if set, serr := c.describe(svc[:i]); serr == nil && set.Entries != nil {
				var names []string
				for _, e := range set.Entries {
					if samePath(e.Service, svc) {
						return nil, err
					}
					names = append(names, e.Service)
				}
				return nil, failf("not_found", "the set %s holds no %s; it holds %s", svc[:i], svc[i+1:], orNothing(names))
			}
		}
		// The answer for a name that the realm holds is its own: its server
		// lacks what the name leads to.
		if r, rerr := c.here(); rerr == nil && !holdsPath(r.names(), svc) {
			who := "the caller's realm holds"
			if r.Realm == nil {
				who = "the host holds"
			}
			return nil, failf("not_found", "%s no service %s; it holds %s", who, svc, orNothing(r.names()))
		}
	}
	return d, err
}

// holdsPath reports whether one of names is the path svc.
func holdsPath(names []string, svc string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return samePath(name, svc) })
}

// meets reports whether one of two names of a realm is below the other.
func meets(a, b string) bool {
	a, b = "/"+strings.TrimPrefix(a, "/")+"/", "/"+strings.TrimPrefix(b, "/")+"/"
	return a != b && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}

// leadsToNoService is the refusal of a call with --realm of a name that leads
// to no service of the host, which source says where it leads instead.
func leadsToNoService(svc, realm, source string) error {
	why := ""
	if source != "" {
		why = " (" + source + ")"
	}
	return usagef("%s of the realm %s leads to no service of the host%s, and a call with --realm reaches only a name that leads to a service of the host: run the command in a task of the realm", svc, realm, why)
}

func orNothing(names []string) string {
	if len(names) == 0 {
		return "nothing"
	}
	return strings.Join(names, ", ")
}

// find returns the endpoint with the given name, or the refusal that names
// the endpoints of the service.
func (d *description) find(svc, name, realm string) (*endpoint, error) {
	var names []string
	for _, ep := range d.Endpoints {
		if ep.Name == name {
			return ep, nil
		}
		names = append(names, ep.Name)
	}
	if realm != "" {
		return nil, failf("not_found", "%s of the realm %s has no endpoint %s; its endpoints are %s", svc, realm, name, orNothing(names))
	}
	return nil, failf("not_found", "%s has no endpoint %s; its endpoints are %s", svc, name, orNothing(names))
}

func serviceDescribe(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	if len(a.pos) != 1 {
		return usagef("\"sealab service describe\" takes one SERVICE or SERVICE/ENDPOINT")
	}
	svc, name, hasEndpoint, err := splitTarget(a.pos[0])
	if err != nil {
		return err
	}
	// GET of the whole path comes first: an answer that lists endpoints or
	// entries says that the path names a service whole, whatever its parent
	// answers. With --realm, serviceOf reads the names of the realm, and the
	// parent comes first.
	if hasEndpoint && strings.HasPrefix(svc, "/") && a.realm == "" {
		if whole, err := c.describe(a.pos[0]); err == nil && (whole.Endpoints != nil || whole.Entries != nil) {
			svc, hasEndpoint = a.pos[0], false
		}
	}
	d, err := c.serviceOf(svc, a.realm)
	// A path whose parent is no server, or nothing, names a service whole. A
	// set has no member endpoints.
	// The not_found of a name that is held is the answer for the path.
	if hasEndpoint && strings.HasPrefix(svc, "/") && (isNotFound(err) && !c.holdsName(svc, a.realm) || err == nil && d.Endpoints == nil) {
		svc, hasEndpoint = a.pos[0], false
		d, err = c.serviceOf(svc, a.realm)
	}
	if err != nil {
		return err
	}
	width := outputWidth(c.stdout, c.getenv)
	if !hasEndpoint {
		if c.json {
			b, _ := json.Marshal(d)
			if a.realm == "" {
				b = d.raw
			}
			return c.write(printRaw(c.stdout, b))
		}
		if d.Entries != nil {
			return c.write(renderSet(c.stdout, svc, a.realm, d.Entries))
		}
		return c.write(renderService(c.stdout, d, a.realm, width))
	}
	ep, err := d.find(svc, name, a.realm)
	if err != nil {
		return err
	}
	if c.json {
		return c.write(printRaw(c.stdout, ep.raw))
	}
	return c.write(renderEndpoint(c.stdout, d.Service, ep, a.realm, width))
}

// holdsName reports whether the caller's realm, or with realm the realm, holds
// the path svc. It reports false when the names cannot be read.
func (c *client) holdsName(svc, realm string) bool {
	if realm == "" {
		r, err := c.here()
		return err == nil && holdsPath(r.names(), svc)
	}
	var shown realmOut
	if _, err := c.call(realmService, "Show", map[string]string{"realm": realm}, &shown); err != nil {
		return false
	}
	return slices.ContainsFunc(shown.Services, func(n nameOut) bool { return samePath(n.Name, svc) })
}

// isNotFound reports whether err has the code not_found, from the socket or
// from the command itself.
func isNotFound(err error) bool {
	var ce *cliError
	return isCode(err, "not_found") || errors.As(err, &ce) && ce.code == "not_found"
}

// mayCallAs refuses a call with --realm of one of the system's services:
// their answers are about the caller, so the answer would not be about the
// realm.
func mayCallAs(svc, realm string) error {
	if realm == "" || allows[find.Today(svc)] == "" {
		return nil
	}
	return usagef(
		"\"sealab service call --realm\" cannot call %s", svc)
}

func serviceCall(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	if len(a.pos) == 0 {
		return usagef("\"sealab service call\" needs SERVICE/ENDPOINT")
	}
	svc, name, hasEndpoint, err := splitTarget(a.pos[0])
	if err != nil {
		return err
	}
	if !hasEndpoint {
		return usagef("%q has no endpoint; write SERVICE/ENDPOINT", a.pos[0])
	}
	if err := mayCallAs(svc, a.realm); err != nil {
		return err
	}
	in := callInput{rest: a.pos[1:]}
	if err := in.check(); err != nil {
		return err
	}
	// A body that cannot be read fails before any request.
	src, err := in.open(c.stdin, "the body")
	if err != nil {
		return err
	}
	if src != nil {
		defer src.Close()
	}
	d, err := c.serviceOf(svc, a.realm)
	if err != nil {
		return err
	}
	if d.served {
		return leadsToNoService(svc, a.realm, d.Source)
	}
	ep, err := d.find(svc, name, a.realm)
	if err != nil {
		return err
	}
	// With --realm, the call goes to the caller's own name that the
	// realm's name leads to.
	target := svc
	if a.realm != "" {
		target = ""
		var shown realmOut
		if _, err := c.call(realmService, "Show", map[string]string{"realm": a.realm}, &shown); err != nil {
			return err
		}
		held := false
		for _, n := range shown.Services {
			if samePath(n.Name, svc) {
				target, held = n.To, true
			}
		}
		if !held {
			return failf("not_found", "the realm %s holds no name %s now", a.realm, svc)
		}
		if target == "" {
			return usagef("%s of the realm %s leads to no service of the host: a call with --realm reaches only a name that leads to a service of the host; call %s in a task of the realm", svc, a.realm, svc)
		}
	}
	sock, err := c.socket()
	if err != nil {
		return err
	}
	path := find.URL(target, name)
	if !ep.hasSchemas() {
		if len(in.rest) > in.bodyArgs {
			return usagef("%s/%s has no schemas; give its body whole, as '{...}', @FILE or -", svc, name)
		}
		if in.bodyArgs == 1 && src == nil {
			// A body on the command line is sent as given.
			src = &bodySource{r: strings.NewReader(in.rest[0]), length: int64(len(in.rest[0])), what: "the argument"}
		}
		err := callStream(c.ctx, sock, path, src, c.stdout)
		if isBrokenPipe(err) {
			return &exitError{code: 141}
		}
		return err
	}
	payload, err := in.body(src, svc+"/"+name, ep)
	if err != nil {
		return err
	}
	answer, err := doContext(c.ctx, 0, sock, http.MethodPost, path, payload)
	if err != nil {
		return err
	}
	if c.json {
		return c.write(printRaw(c.stdout, answer))
	}
	return c.write(printAnswer(c.stdout, answer, isTerminal(c.stdout)))
}

// callInput is what a command line gives as the input of a call: the
// arguments after the target.
type callInput struct {
	rest     []string
	bodyArgs int
}

// check refuses a mix of pairs and a body.
func (in *callInput) check() error {
	in.bodyArgs = 0
	for _, a := range in.rest {
		if isBodyArgument(a) {
			in.bodyArgs++
		}
	}
	if in.bodyArgs > 0 && len(in.rest) > 1 {
		return usagef("a body ('{...}', @FILE or -) stands alone; give the body or only KEY=VALUE pairs")
	}
	return nil
}

// isBodyArgument reports whether a command-line argument after the target is
// a body and not a KEY=VALUE pair. The first character decides, so that the
// command needs no description to tell them apart: a body starts with "{" or
// "@", or is a lone "-". A member whose name starts with "{" or "@" cannot be
// set with a pair; send it in a body.
func isBodyArgument(a string) bool {
	return a == "-" || strings.HasPrefix(a, "{") || strings.HasPrefix(a, "@")
}

// body returns the JSON body of a call to target, an endpoint with schemas:
// the body of src, the body argument, or the pairs typed by ep's input schema.
func (in *callInput) body(src *bodySource, target string, ep *endpoint) ([]byte, error) {
	switch {
	case src != nil:
		return src.readAll()
	case in.bodyArgs == 1:
		return []byte(in.rest[0]), nil
	}
	b, err := buildBody(target, ep, in.rest)
	if err != nil {
		return nil, usagef("%s", err.Error())
	}
	return b, nil
}

// open opens the body that @FILE or - names, and returns nil for any other
// input. check has passed. noun says what the file holds in the message of a
// file that cannot be read.
func (in *callInput) open(stdin io.Reader, noun string) (*bodySource, error) {
	if in.bodyArgs != 1 {
		return nil, nil
	}
	spec := in.rest[0]
	switch {
	case spec == "-":
		return &bodySource{r: stdin, length: lengthOf(stdin), what: "standard input"}, nil
	case strings.HasPrefix(spec, "@"):
		path := spec[1:]
		if path == "" {
			return nil, usagef("@FILE needs a path")
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, failf("invalid_argument", "cannot read %s: %v", noun, err)
		}
		return &bodySource{r: f, length: lengthOf(f), what: path, file: f}, nil
	}
	return nil, nil
}

// bodySource is a body that a file or standard input holds.
type bodySource struct {
	r io.Reader
	// length is the size of a regular file, and -1 when it is not known.
	length int64
	what   string
	file   *os.File
}

func (b *bodySource) Close() {
	if b.file != nil {
		b.file.Close()
	}
}

// readAll reads the body of a call to an endpoint with schemas, of at most
// maxAnswer bytes.
func (b *bodySource) readAll() ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(b.r, maxAnswer+1))
	if err != nil {
		return nil, failf("invalid_argument", "cannot read the body %s: %v", b.what, err)
	}
	if len(data) > maxAnswer {
		return nil, failf("invalid_argument", "the body %s is larger than %d MiB", b.what, maxAnswer>>20)
	}
	return data, nil
}

// lengthOf returns the size of r when it is a regular file, and -1 otherwise.
func lengthOf(r io.Reader) int64 {
	f, ok := r.(*os.File)
	if !ok {
		return -1
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return -1
	}
	off, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return -1
	}
	return info.Size() - off
}
