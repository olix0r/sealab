package proxy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/inbox"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
)

// ErrNoService is what Local.Serve returns when the realm holds no name at the
// path of the kind.
var ErrNoService = errors.New("the realm holds no name at the path")

// ErrNoAddress is what an error of Local.Serve matches when the address itself
// cannot be made, such as one that a program of another path holds.
var ErrNoAddress = errors.New("the address cannot be made")

type addressError struct{ error }

func (addressError) Is(target error) bool { return target == ErrNoAddress }

// Local says which addresses a program that is not the task's entry point, a
// front or "sealab proxy", serves for the program that it runs. It serves them
// with the handlers and the bounds of sealab-proxy, and another program of the
// task knows them as a proxy's.
type Local struct {
	// Socket is the realm socket, and Trace the value of service.TraceEnv.
	Socket, Trace string
	// Dir holds the unix addresses; DefaultDir when "".
	Dir string
	// Kind is the kind to serve for the realm's name Path, or nil for none.
	Kind *Kind
	Path string
	// Telemetry is the path of the intake of telemetry, or "" for none. Its
	// address is served when the realm holds it with the protocol of OTLP.
	Telemetry string
	// OTLPAddress is the address of OTLP; OTLPAddress when "".
	OTLPAddress string
	// Private makes each address one of this program alone, in place of the
	// kind's and of OTLPAddress: a unix socket with the process id in its name,
	// and a port that the system picks. Served says where each one is. Nobody
	// else listens there, so Serve takes no lock and asks no holder.
	Private bool
	// Stderr gets one line when the address of OTLP cannot be made beside a
	// kind; nil drops it.
	Stderr io.Writer
	// BeforeListen, when set, runs once before the first listen, and only when
	// there is an address to make.
	BeforeListen func()
}

// Served are the addresses that Local.Serve made.
type Served struct {
	// Address is the address of the kind, and OTLP that of OTLP, each "" when
	// this program serves none.
	Address, OTLP string
	// Notes are the lines about calls that failed.
	Notes   *Notes
	closers []func()
}

// Serving says whether this program serves an address, which then ends with it.
func (s *Served) Serving() bool { return len(s.closers) > 0 }

// Close ends each address that Serve made, and removes its socket.
func (s *Served) Close() {
	for _, c := range s.closers {
		c()
	}
	s.closers = nil
}

// WriteNotes writes each note as one line to w.
func (s *Served) WriteNotes(w io.Writer) { s.Notes.write(w) }

// Path returns the path that the realm must hold for the kind, as the value of
// the kind's variable in environ or the default gives it. A value that is no
// path is an error.
func (k Kind) Path(environ []string) (string, error) {
	path, _, err := k.service(environ)
	return path, err
}

// Protocol returns the protocol of the service at path, which is "" for a
// service that states none.
func Protocol(ctx context.Context, socket, trace, path string) (string, error) {
	ctx = connectclient.KeepAbsent(connectclient.With(ctx, trace))
	defer connectclient.CloseAll(ctx)
	e, err := at(ctx, socket, path, ReadTimeout)
	switch {
	case err != nil:
		return "", err
	case e == nil:
		return "", fmt.Errorf("this realm holds no name %s", path)
	case e.Error != nil:
		return "", fmt.Errorf("the realm socket cannot describe the name %s now: %s", path, e.Error.Message)
	}
	return e.Protocol, nil
}

// Serve reads the description of Path and of Telemetry, and serves each address
// that the realm describes. Without Private, an address that another proxy of
// the task serves for the same kind and path, or for the same path of OTLP, is
// left to it. So is the address of a kind whose proxy is at its bound of
// connections: its path cannot be read.
//
// The error is that of the kind, or, with no kind, that of the address of OTLP.
// Served is never nil, and can serve the address of OTLP beside an error of the
// kind.
func (l Local) Serve(ctx context.Context) (*Served, error) {
	s := &Served{Notes: NewNotes()}
	ctx = connectclient.With(ctx, l.Trace)
	start := connectclient.KeepAbsent(ctx)
	var paths []string
	if l.Kind != nil {
		paths = append(paths, l.Path)
	}
	if l.Telemetry != "" {
		paths = append(paths, l.Telemetry)
	}
	held := readPaths(start, l.Socket, paths)
	connectclient.CloseAll(start)
	unlock := func() {}
	defer func() { unlock() }()
	dir := cmp.Or(l.Dir, DefaultDir)
	// lock keeps two programs that start at once from taking each other's
	// socket for a stale one.
	locked := false
	lock := func() error {
		if locked {
			return nil
		}
		if l.BeforeListen != nil {
			l.BeforeListen()
		}
		if l.Private {
			locked = true
			return nil
		}
		u, err := lockDir(dir)
		if err != nil {
			return addressError{err}
		}
		unlock, locked = u, true
		return nil
	}

	var kindErr error
	if k := l.Kind; k != nil {
		if l.Private {
			own := k.private()
			k = &own
		}
		addr := k.LocalAddress(dir)
		var problem error
		if err := held.Failed[l.Path]; err != nil {
			problem = err
		} else if absent, err := k.judge(held, l.Path); absent {
			problem = ErrNoService
		} else {
			problem = err
		}
		switch {
		case problem != nil:
			// The realm cannot describe the path now, and an address that a
			// proxy serves for it already stays good.
			if l.Private {
				kindErr = problem
				break
			}
			kind, path, err := probe(k.Network, addr)
			if !errors.Is(err, errFull) && (err != nil || kind != k.Name || path != l.Path) {
				kindErr = problem
			}
		default:
			kindErr = lock()
			if kindErr != nil {
				break
			}
			ln, err := k.Listen(dir, l.Path)
			var unmarked unmarkedError
			errors.As(err, &unmarked)
			switch {
			case errors.Is(err, ErrServed) || unmarked.full:
			case unmarked.silent:
				kindErr = addressError{fmt.Errorf("the address %s of the kind %s is held by a program that did not answer as a %s within %g second: it can be another program, or a proxy that is stopped or has no free connection", addr, k.Name, Name, probeTimeout.Seconds())}
			case err != nil:
				kindErr = addressError{err}
			default:
				many := connectclient.New(l.Socket, l.Trace)
				many.HTTP2 = k.HTTP2
				to := connectclient.Forward(many)
				s.add(ln, serve(ln, *k, k.Handle(to, l.Path, s.Notes), linker.StillTimeout), many)
				s.Address = ln.Addr().String()
			}
		}
	}

	var otlpErr error
	if l.Kind == nil {
		// Nothing else is asked for, so a path with no address is an error.
		otlpErr = cmp.Or(held.Failed[l.Telemetry], ErrNoService)
	}
	if e := held.entry(l.Telemetry); e != nil && e.Protocol == otlp.Protocol && e.Error == nil {
		if otlpErr = lock(); otlpErr == nil {
			addr := cmp.Or(l.OTLPAddress, OTLPAddress)
			if l.Private {
				addr = anyPort
			}
			ln, err := net.Listen("tcp", addr)
			switch {
			case err == nil:
				c := connectclient.New(l.Socket, l.Trace)
				s.add(ln, serve(ln, Kind{}, otlpHandler(connectclient.Forward(c), l.Telemetry), linker.StillTimeout), c)
				s.OTLP = ln.Addr().String()
			case errors.Is(err, syscall.EADDRINUSE) && (l.Kind != nil || otlpServed(addr, l.Telemetry)):
				// Telemetry is no part of what the program of a kind needs,
				// so a holder of the address is not looked at.
			default:
				otlpErr = addressError{fmt.Errorf("cannot listen at the address %s of OTLP: %w", addr, err)}
			}
		}
	}
	if l.Kind == nil {
		return s, otlpErr
	}
	if otlpErr != nil && l.Stderr != nil {
		fmt.Fprintf(l.Stderr, "%s: the telemetry of this realm's name %s is not served: %v\n", Name, l.Telemetry, otlpErr)
	}
	return s, kindErr
}

// anyPort is the address of a port of the loopback that the system picks.
const anyPort = "127.0.0.1:0"

// private is the kind with an address of this process alone.
func (k Kind) private() Kind {
	if k.Network == "unix" {
		ext := filepath.Ext(k.Address)
		k.Address = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(k.Address, ext), os.Getpid(), ext)
	} else {
		k.Address = anyPort
	}
	return k
}

func (s *Served) add(ln net.Listener, srv *http.Server, c *connectclient.Client) {
	s.closers = append(s.closers, func() {
		// The listener first: a server whose goroutine has not run yet would
		// close it later, and the socket would stay.
		ln.Close()
		srv.Close()
		c.Close()
	})
}

// readPaths reads the descriptions at the paths, all at once.
func readPaths(ctx context.Context, socket string, paths []string) realmHolds {
	h := realmHolds{Failed: map[string]error{}}
	var mu sync.Mutex
	var reads sync.WaitGroup
	slices.Sort(paths)
	for _, path := range slices.Compact(paths) {
		reads.Go(func() {
			e, err := at(ctx, socket, path, ReadTimeout)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				h.Failed[path] = err
			case e != nil:
				h.Entries = append(h.Entries, *e)
			}
		})
	}
	reads.Wait()
	return h
}

// entry is the entry of the path, or nil.
func (h realmHolds) entry(path string) *entry {
	for i, e := range h.Entries {
		if path != "" && find.URL(e.Service) == find.URL(path) {
			return &h.Entries[i]
		}
	}
	return nil
}

// lockDir makes dir and takes its lock, which the returned function gives back.
// The file is closed in each program that this one starts.
func lockDir(dir string) (unlock func(), err error) {
	if err := inbox.MakeDir(dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// otlpMarkPattern finds the name of the realm in the 404 of otlpHandler.
var otlpMarkPattern = regexp.MustCompile(regexp.QuoteMeta(Name) + ` serves OTLP over HTTP for the name (\S+): POST `)

// otlpServed says whether a proxy serves the address of OTLP for the path.
func otlpServed(addr, path string) bool {
	status, body, err := getRoot("tcp", addr)
	m := otlpMarkPattern.FindStringSubmatch(body)
	return err == nil && status == http.StatusNotFound && m != nil && m[1] == path
}
