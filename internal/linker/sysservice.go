package linker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// ServiceProtocol is what the service of /sys/service states.
const ServiceProtocol = "sealab.olix0r.net/service/v1"

// answerObject is the answer of an endpoint of /sys/service: an object of JSON
// that the realm already built.
type answerObject struct{ body []byte }

func (a answerObject) MarshalJSON() ([]byte, error) { return a.body, nil }

// JSONSchema allows any object: the members are those of GET / and of a
// description, which the endpoint's prose names.
func (answerObject) JSONSchema() *jsonschema.Schema { return &jsonschema.Schema{Type: "object"} }

type listServicesOutput = answerObject

type describeServiceInput struct {
	Service string `json:"service" jsonschema:"The path of the service, or of a set, as the realm holds it, such as /model/anthropic. At most 1024 bytes."`
}

// servicesService returns the service of /sys/service of the realm, which says
// what the realm holds. It reaches each server by a delivery, with the caller.
func (l *Linker) servicesService(realm *Realm) service.Service {
	return service.Service{
		Name:        ServicePath,
		Protocol:    ServiceProtocol,
		Description: "Says what the realm holds, and changes nothing.",
		Endpoints: []service.Endpoint{{
			Name:        "List",
			Description: "Lists what the realm holds. It takes no input. The answer has realm, with name, task, memory_max, processes_max, cpu_max, live_max and owned, which the host's answer lacks; services, the description of each service that the realm holds, at most 256, with cut true when the list is cut; and images, networks, devices, tethers and volumes. Errors: unavailable when the realm is answering other requests for descriptions.",
			Examples: []service.Example{{
				Input:  `{}`,
				Output: `{"realm":{"name":"desk","task":"p07dq4ze"},"services":[{"service":"/sys/service","description":"Says what the realm holds, and changes nothing.","endpoints":[{"name":"List","description":"Lists what the realm holds."}]}]}`,
			}},
			Call: service.Typed(func(ctx context.Context, _ struct{}) (listServicesOutput, error) {
				w := newAnswerBuffer()
				realm.delivering().serveRoot(w, askedBy(ctx), "")
				return w.answer()
			}),
		}, {
			Name:        "Describe",
			Description: "Gives the description of one service: service, description, endpoints, and protocol and server when it has them, or, for a set, entries. Errors: invalid_argument when service is no path of at most 1024 bytes; not_found when the realm holds no such name; unavailable when the service cannot be described now.",
			Examples: []service.Example{{
				Input:  `{"service":"/sys/version"}`,
				Output: `{"service":"/sys/version","description":"Says which build of sealab runs here.","endpoints":[{"name":"Get","description":"Gives the builds."}]}`,
			}},
			Call: service.Typed(func(ctx context.Context, in describeServiceInput) (answerObject, error) {
				parts, ok := splitPath(in.Service)
				if !ok || len(in.Service) > maxAskPath {
					return answerObject{}, service.Errorf(service.InvalidArgument, "service is a path of at most %d bytes", maxAskPath)
				}
				w := newAnswerBuffer()
				realm.delivering().describe(w, askedBy(ctx), parts)
				return w.answer()
			}),
		}},
	}
}

// askedBy returns a request of the life of ctx, for the handlers of GET of the
// realm.
func askedBy(ctx context.Context) *http.Request {
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+upstreamHost+"/", nil)
	return r
}

// describe answers GET of the path of parts, when it is a service or a set.
func (m *Realm) describe(w http.ResponseWriter, r *http.Request, parts []string) {
	if key := todayKey(parts[0]); key != parts[0] && !m.held.has(parts[0]) {
		parts = todayParts(key, parts[1:])
	}
	f := m.find(parts)
	if f.kind != paths.Server && m.serveIfSet(w, r, parts) {
		return
	}
	asked := strings.Join(parts[:f.used], "/")
	_, served := f.h.(*serverCall)
	switch {
	case f.kind == paths.NotFound || badEndpoint(parts, f):
		service.WriteError(w, service.Errorf(service.NotFound, "%s", m.notFound("/"+strings.Join(parts, "/"))))
	case f.kind != paths.Server || f.h == nil:
		service.WriteError(w, service.Errorf(service.Unavailable, "%s", f.message))
	case len(f.below) == 0:
		m.serveDescription(w, r, asked, asked)
	case served:
		m.serveDescription(w, r, strings.Join(parts, "/"), f.target, f.below...)
	case len(parts) == f.used:
		m.serveDescription(w, r, asked, f.target, f.below...)
	default:
		service.WriteError(w, service.Errorf(service.NotFound, "not found"))
	}
}

// delivering returns a copy of m that reads the description of each server by a
// delivery.
func (m *Realm) delivering() *Realm {
	return &Realm{name: m.name, path: m.path, t: m.t, all: m.all, held: m.held, child: m.child, self: m.self, volumes: m.volumes, log: m.log, describeTimeout: m.describeTimeout, describing: m.describing, clock: m.clock, delivers: true}
}

// delivered returns the handler of a server that a delivery of m's realm
// reaches: each request goes on a connection that the server takes, and the
// server's refusal of a delivery is the answer.
func (m *Realm) delivered(d destination) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := m.connectionTo(r.Context(), d)
		var refused refusal
		if errors.As(err, &refused) {
			service.WriteError(w, refused.e)
			return
		}
		UpstreamDial(func(context.Context) (net.Conn, error) { return conn, err }).ServeHTTP(w, r)
	})
}

// connectionTo delivers one end of a new connection to the server d, and
// returns the other.
func (m *Realm) connectionTo(ctx context.Context, d destination) (net.Conn, error) {
	l := m.t.(*realmTable).l
	ours, theirs, err := connPair()
	if err != nil {
		return nil, err
	}
	defer theirs.Close()
	trace, ok := ctx.Value(traceKey{}).(service.TraceParent)
	if !ok {
		trace, _ = service.NextHop(nil)
	}
	server, done, err := dialDelivery(ctx, l.deliverWait, d.dial)
	if err == nil {
		defer done()
		var a accepted
		a, err = deliver(server, newConnect(trace.String(), m.path.From(d.realm).String(), d.name, d.rest, "", nil), theirs)
		if err == nil && a.wire == wireFrames {
			err = errBrokenReply
		}
		if err == nil {
			err = switched(server)
		}
	}
	if err != nil {
		ours.Close()
		return nil, err
	}
	return ours, nil
}

// answerBuffer is the writer of an answer that the Linker reads itself.
type answerBuffer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newAnswerBuffer() *answerBuffer { return &answerBuffer{header: http.Header{}} }

func (a *answerBuffer) Header() http.Header { return a.header }

func (a *answerBuffer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *answerBuffer) Write(p []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(p)
}

// answer returns the object of a successful answer, or the error of a refusal.
func (a *answerBuffer) answer() (answerObject, error) {
	body := bytes.TrimSpace(a.body.Bytes())
	if a.status != http.StatusOK {
		var e service.Error
		if err := json.Unmarshal(body, &e); err != nil || e.Code == "" {
			return answerObject{}, service.Errorf(service.Unavailable, "the service cannot be described")
		}
		return answerObject{}, &e
	}
	return answerObject{body}, nil
}
