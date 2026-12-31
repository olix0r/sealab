package gitservice

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// Config is the configuration of a git service. It comes from the unit, and
// no call changes it.
type Config struct {
	// Name is the service's name, such as git.sealab.
	Name string
	// Remote is the URL of the remote, as git takes it.
	Remote string
	// Copy is the directory of the service's bare copy of the remote. New
	// makes the copy when the directory holds none.
	Copy string
	// Allow are the patterns of the refs that a caller may push; see
	// Allowed. With none, the service pushes no ref.
	Allow []string
	// ForwardOnly are the patterns, as those of Allow, of the refs that a
	// push may only fast-forward or make. They allow no push.
	ForwardOnly []string
	// Key is the file of the private key of SSH, or empty. The file
	// known_hosts in its directory holds the remote's host key.
	Key string
	// Address is the name or the IP address that SSH dials in the place of
	// the host of Remote, or empty. It needs Key, and a Remote over SSH. The
	// port stays that of Remote, and known_hosts holds the host key under the
	// host of Remote.
	Address string
	// Log takes the record: one line for each call.
	Log *slog.Logger
	// Env is the environment of git, which New completes. Tests set PATH.
	Env []string
	// MaxPush is the most bytes of a body of Push that the service reads;
	// DefaultMaxPush when it is 0.
	MaxPush int64
	// MaxCalls is the most calls that run at once; DefaultMaxCalls when it
	// is 0. One more answers unavailable.
	MaxCalls int
	// Timeout ends a call, also one whose body still moves; DefaultTimeout
	// when it is 0.
	Timeout time.Duration
}

// The bounds of a service whose configuration gives none.
const (
	DefaultMaxPush  = 64 << 20
	DefaultMaxCalls = 8
	DefaultTimeout  = 10 * time.Minute
)

// quarantine starts the name of the directory, in the copy's objects, that
// holds what one push brought. git calls it so in git-receive-pack(1),
// "Quarantine environment".
const quarantine = "quarantine-"

// KnownHosts is the file of the remote's host key, in the directory of the
// key of SSH.
const KnownHosts = "known_hosts"

// Service is a git service.
type Service struct {
	c   Config
	env []string
	// fetching is held for each fetch from the remote into the copy: git
	// takes a lock on each ref that a fetch writes, and a second fetch at
	// once fails on the lock. Nothing else writes a ref of the copy: a push
	// writes its pack in a quarantine, and pushes to the remote by its URL,
	// so it runs at once with anything.
	fetching sync.Mutex
	// calls holds a token for each call that runs.
	calls chan struct{}
}

// New checks c and makes the copy when c.Copy holds none.
func New(c Config) (*Service, error) {
	if c.Name == "" || c.Remote == "" || c.Copy == "" || c.Log == nil {
		return nil, errors.New("a git service needs a name, a remote, a copy and a log")
	}
	if strings.HasPrefix(c.Remote, "-") {
		return nil, errors.New("the remote starts with -, and git would read it as an option")
	}
	if c.MaxPush < 0 || c.MaxCalls < 0 || c.Timeout < 0 {
		return nil, errors.New("a bound of a git service is below 0")
	}
	c.MaxPush = cmp.Or(c.MaxPush, DefaultMaxPush)
	c.MaxCalls = cmp.Or(c.MaxCalls, DefaultMaxCalls)
	c.Timeout = cmp.Or(c.Timeout, DefaultTimeout)
	for _, p := range slices.Concat(c.Allow, c.ForwardOnly) {
		if !ValidPattern(p) {
			return nil, fmt.Errorf("the pattern %q is not the name of a ref that starts with refs/ and has at most one *", p)
		}
	}
	dial, err := dialOptions(c)
	if err != nil {
		return nil, err
	}
	env := append(slices.Clone(c.Env),
		"HOME="+os.TempDir(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
	)
	if c.Key != "" {
		known := filepath.Join(filepath.Dir(c.Key), KnownHosts)
		for _, f := range []string{c.Key, known} {
			info, err := os.Stat(f)
			if err != nil || !info.Mode().IsRegular() {
				return nil, fmt.Errorf("the file %s is not there, or is not a regular file", f)
			}
			if perm := info.Mode().Perm(); f == c.Key && perm != 0o600 && perm != 0o400 {
				return nil, fmt.Errorf("the key file has mode %04o, and the service takes a key only of mode 0600 or 0400", perm)
			}
			if strings.ContainsAny(f, "' \t\n") {
				return nil, fmt.Errorf("the path %s holds a quote or white space, which the command of SSH does not carry", f)
			}
		}
		// The host key comes from known_hosts alone, and a host that is
		// not in it is refused; SSH asks nothing and reads no config.
		env = append(env, fmt.Sprintf("GIT_SSH_COMMAND=ssh -F /dev/null -i '%s' -o IdentitiesOnly=yes -o UserKnownHostsFile='%s' -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o BatchMode=yes -o ConnectTimeout=30%s", c.Key, known, dial))
	}
	s := &Service{c: c, env: env, calls: make(chan struct{}, c.MaxCalls)}
	if err := s.makeCopy(); err != nil {
		return nil, err
	}
	return s, nil
}

// remoteKey is the setting of the copy that records the remote that fills
// it. New writes it when it makes the copy, and takes a copy again only when
// it names the same remote: the service pushes from the copy's objects, so a
// copy of another remote, or one that the service did not make, could send
// the remote what no push of a caller brought.
const remoteKey = "sealab.remote"

// makeCopy makes the bare copy in c.Copy when the directory is absent or
// empty, and else checks that it is a copy that the service made of c.Remote.
// It refuses every other directory, and changes nothing in it. It gives the
// copy its settings: the copy runs no gc of its own, because a gc at the same
// time as a call that reads a pack is a race that git does not promise to
// win. It removes each quarantine that a push left, as a push does when the
// service stops in its middle.
func (s *Service) makeCopy() error {
	ctx := context.Background()
	entries, err := os.ReadDir(s.c.Copy)
	switch {
	case errors.Is(err, fs.ErrNotExist) || err == nil && len(entries) == 0:
		if err := os.MkdirAll(s.c.Copy, 0o700); err != nil {
			return err
		}
		cmd := gitCommand(ctx, s.env, s.c.Copy, "init", "--bare", "--quiet", "--object-format=sha1")
		if out, err := cmd.CombinedOutput(); err != nil {
			return gitError("init", err, string(out))
		}
		if err := gitTo(ctx, s.env, s.c.Copy, nil, io.Discard, "config", remoteKey, s.c.Remote); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		if err := s.checkCopy(ctx); err != nil {
			return fmt.Errorf("the directory %s %v; move it away, or remove it, and the service makes a new copy there at its start", s.c.Copy, err)
		}
	}
	for _, kv := range [][2]string{{"gc.auto", "0"}, {"maintenance.auto", "false"}, {"core.logAllRefUpdates", "false"}} {
		if err := gitTo(ctx, s.env, s.c.Copy, nil, io.Discard, "config", kv[0], kv[1]); err != nil {
			return err
		}
	}
	left, _ := filepath.Glob(filepath.Join(s.c.Copy, "objects", quarantine+"*"))
	for _, q := range left {
		if err := os.RemoveAll(q); err != nil {
			return err
		}
	}
	return nil
}

// checkCopy says why c.Copy, a directory that is not empty, is no copy that
// the service made of c.Remote.
func (s *Service) checkCopy(ctx context.Context) error {
	out, err := gitRun(ctx, s.env, s.c.Copy, nil, "rev-parse", "--is-bare-repository", "--show-object-format")
	if err != nil {
		return errors.New("is not empty, and is no repository of git")
	}
	switch f := strings.Fields(string(out)); {
	case len(f) != 2 || f[0] != "true":
		return errors.New("is a repository that is not bare")
	case f[1] != "sha1":
		return fmt.Errorf("is a repository of %s, and the service's copy is of sha1", f[1])
	}
	out, err = gitRun(ctx, s.env, s.c.Copy, nil, "config", "--get", remoteKey)
	switch remote := strings.TrimSuffix(string(out), "\n"); {
	case err != nil:
		return fmt.Errorf("names no remote in its setting %s, which the service writes when it makes a copy", remoteKey)
	case remote != s.c.Remote:
		return fmt.Errorf("is a copy of %s, and the service's remote is %s", remote, s.c.Remote)
	}
	return nil
}

// Handler is the handler of the service.
func (s *Service) Handler() http.Handler {
	return service.Handler(s.Services()...)
}

// forwardOnly is what the description of Push says of the patterns of
// ForwardOnly.
func (s *Service) forwardOnly() string {
	if len(s.c.ForwardOnly) == 0 {
		return ""
	}
	return "Except a ref that matches " + strings.Join(s.c.ForwardOnly, " ") + ": it moves by a fast-forward alone, from a commit to a commit that holds it, and the service refuses the whole push, invalid_argument, when its move from OLD to NEW is another. "
}

// admit is the Admit of the endpoint. It takes a place among the calls that
// run at once, and returns the function that gives it back. With no place free,
// it writes the call's line of record, and answers unavailable. The place is
// taken before the body is read: a call that waited for its body before its
// place would hold a connection and a buffer outside the bound.
func (s *Service) admit(endpoint string) func(context.Context) (func(), error) {
	return func(ctx context.Context) (func(), error) {
		scope, err := service.Scope(ctx)
		if err != nil {
			return nil, err
		}
		select {
		case s.calls <- struct{}{}:
			return func() { <-s.calls }, nil
		default:
			err := service.Errorf(service.Unavailable, "the service runs %d call(s) at once, the most that its unit allows with --max-calls; call again later", cap(s.calls))
			s.c.Log.Info("call", slog.String("endpoint", endpoint), slog.String("realm", scope.String()), slog.String("result", "refused"), slog.String("error", err.Error()))
			return nil, err
		}
	}
}

// late is the error of a call that passed s.c.Timeout.
func (s *Service) late() error {
	return service.Errorf(service.Unavailable, "the call passed %v, the time that the service's unit allows a call with --timeout", s.c.Timeout)
}

// bounded is the body of a call. A read fails after ctx ends, and when the
// body passes max bytes; err keeps why.
type bounded struct {
	s   *Service
	ctx context.Context
	r   io.Reader
	max int64
	n   int64
	err error
}

func (b *bounded) Read(p []byte) (int, error) {
	if b.err == nil && b.ctx.Err() != nil {
		b.err = b.s.late()
	}
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.r.Read(p)
	if b.n += int64(n); b.n > b.max {
		b.err = service.Errorf(service.InvalidArgument, "the body passes %d bytes, the most of a push that the service's unit allows with --max-push", b.max)
		return 0, b.err
	}
	// The unit's server ends a read of a body that stops moving.
	if errors.Is(err, os.ErrDeadlineExceeded) {
		b.err = b.s.late()
		return n, b.err
	}
	return n, err
}

// why is the error to answer for err, a failure of the call whose body is b:
// the bound that the call passed, when it passed one.
func (b *bounded) why(err error) error {
	if b.err != nil {
		return b.err
	}
	if errors.Is(b.ctx.Err(), context.DeadlineExceeded) {
		return b.s.late()
	}
	return err
}

// Services returns the service, for service.Handler.
func (s *Service) Services() []service.Service {
	return []service.Service{{
		Name:     s.c.Name,
		Protocol: Protocol,
		Description: "A git repository, the remote that this service is bound to, of the protocol " + Protocol + ". " +
			"A client uses it through git: git clone sealab::NAME DIR, where NAME is the path that this realm holds the service under, such as git or git/sealab, and then git fetch, git push, jj git fetch and jj git push. " +
			"The program git-remote-sealab, beside sealab, is git's helper for that URL, and makes the three calls. " +
			"The service fetches from the remote at each Refs, gives the commits that a caller lacks as a git bundle, and pushes a ref to the remote only when its configuration allows the ref. It deletes no ref. " +
			"An object id is of SHA-1, 40 hexadecimal digits in lower case, the hash of the service's copy and of its bundles; the service refuses a longer id. " +
			fmt.Sprintf("A call ends after %v, and at most %d calls run at once: one more answers unavailable.", s.c.Timeout, s.c.MaxCalls),
		Endpoints: []service.Endpoint{
			{
				Name:        "Refs",
				Description: "Fetches from the remote into the service's copy, and returns the remote's branches, its tags and the branch of its HEAD. unavailable: the remote cannot be reached, the service's record says why; or the remote's ids are not of SHA-1.",
				Examples:    []service.Example{{Input: `{}`, Output: `{"head":"refs/heads/main","refs":[{"ref":"refs/heads/main","id":"9fceb02d0ae598e95dc970b74767f19372d61af8"}]}`}},
				Call:        service.Typed(s.refs),
				Admit:       s.admit("Refs"),
			},
			{
				Name: "Fetch",
				Description: "Returns a git bundle of version 2, as gitformat-bundle(5) defines it, of the objects that the caller asks for, less what the commits that it holds reach. " +
					"The body is text, a line for each object: \"want ID REF\", an object id of the answer of Refs and the name of a branch or a tag that the bundle gives it; and \"have ID\", a commit that the caller holds. " +
					"The answer is the bundle, a stream of any length: git bundle unbundle /dev/stdin reads it. A bundle that is cut short fails the check of its pack. " +
					"Its prerequisites are the haves that are commits of the service's copy. " +
					"not_found: the copy has no such object, and Refs fetches it. Errors are JSON in the shape of the realm contract. " +
					"A client uses the endpoint through git's helper, git-remote-sealab.",
				Call:  service.Stream(http.HandlerFunc(s.fetch)),
				Admit: s.admit("Fetch"),
			},
			{
				Name: "Push",
				Description: "Pushes refs to the remote. " +
					fmt.Sprintf("The body is text, of at most %d bytes: a line \"OLD NEW REF\" for each ref, where OLD is the id that the caller expects at the remote, 40 zeros for a ref that must not exist, and NEW the id that it asks for; then a blank line; then a git bundle of version 2, as gitformat-bundle(5) defines it, that holds what the remote lacks of the NEW ids. ", s.c.MaxPush) +
					"The service refuses the whole push, invalid_argument, when a ref is outside its configuration, when NEW is 40 zeros, which would delete the ref, when the body passes its bound, when a NEW is no head of the bundle, when the service's copy lacks a prerequisite of the bundle, or when git index-pack --strict refuses the bundle's pack or bytes follow it. " +
					"Otherwise it pushes each ref with a lease on OLD: a ref lands only when the remote holds OLD, and then it may move in any way. " + s.forwardOnly() +
					"What the push brings stays apart from the service's copy, and goes when the push ends; the next Refs fetches what landed. " +
					"The answer is JSON: {\"refs\":[{\"ref\":REF,\"landed\":true}]}, or for a ref that did not land, \"landed\":false and \"reason\". Errors are JSON in the shape of the realm contract. " +
					"A client uses the endpoint through git's helper, git-remote-sealab.",
				Call:  service.Stream(http.HandlerFunc(s.push)),
				Admit: s.admit("Push"),
			},
		},
	}}
}

// refsInput is the body of Refs.
type refsInput struct{}

// refsOutput is the answer of Refs.
type refsOutput struct {
	Head string `json:"head,omitempty" jsonschema:"The branch that the remote's HEAD names, such as refs/heads/main; absent when its HEAD names none."`
	Refs []ref  `json:"refs" jsonschema:"Each branch and each tag of the remote, by name."`
}

type ref struct {
	Ref string `json:"ref" jsonschema:"The full name of the ref, such as refs/heads/main."`
	ID  string `json:"id" jsonschema:"The object id that the ref holds at the remote."`
}

// maxRounds bounds the rounds of Refs: in each, the service lists the remote
// and fetches what the copy lacks, and a remote that moves between the two
// needs another round.
const maxRounds = 3

func (s *Service) refs(ctx context.Context, _ refsInput) (refsOutput, error) {
	scope, err := service.Scope(ctx)
	if err != nil {
		return refsOutput{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.c.Timeout)
	defer cancel()
	began := time.Now()
	out, err := s.refsRounds(ctx)
	result := "ok"
	attrs := []any{slog.String("endpoint", "Refs"), slog.String("realm", scope.String())}
	if err != nil {
		result = "failed"
		attrs = append(attrs, slog.String("error", err.Error()))
	} else {
		attrs = append(attrs, slog.Int("refs", len(out.Refs)))
	}
	s.c.Log.Info("call", append(attrs, slog.String("result", result), slog.Duration("duration", time.Since(began)))...)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return refsOutput{}, s.late()
	}
	var e *service.Error
	if errors.As(err, &e) {
		return refsOutput{}, err
	}
	if err != nil {
		return refsOutput{}, service.Errorf(service.Unavailable, "the service cannot fetch from the remote; the service's record says why")
	}
	return out, nil
}

func (s *Service) refsRounds(ctx context.Context) (refsOutput, error) {
	for range maxRounds {
		out, err := s.lsRemote(ctx)
		if err != nil {
			return refsOutput{}, err
		}
		ids := make([]string, len(out.Refs))
		for i, r := range out.Refs {
			ids[i] = r.ID
		}
		lacked, err := s.lacking(ctx, s.env, ids)
		if err != nil || lacked == "" {
			return out, err
		}
		if err := s.fetchRemote(ctx); err != nil {
			return refsOutput{}, err
		}
		if lacked, err := s.lacking(ctx, s.env, ids); err != nil || lacked == "" {
			return out, err
		}
	}
	return refsOutput{}, fmt.Errorf("the remote moved during each of %d fetches", maxRounds)
}

// lacking returns the first of ids that the copy lacks, with env as the
// environment of git, or "" when it holds each.
func (s *Service) lacking(ctx context.Context, env []string, ids []string) (string, error) {
	types, err := objectTypes(ctx, env, s.c.Copy, ids)
	if err != nil {
		return "", err
	}
	for _, id := range ids {
		if types[id] == "" || types[id] == "missing" {
			return id, nil
		}
	}
	return "", nil
}

// lsRemote lists the remote's branches, its tags and its HEAD.
func (s *Service) lsRemote(ctx context.Context) (refsOutput, error) {
	raw, err := gitRun(ctx, s.env, s.c.Copy, nil, "ls-remote", "--symref", s.c.Remote)
	if err != nil {
		return refsOutput{}, err
	}
	out := refsOutput{Refs: []ref{}}
	for line := range strings.Lines(string(raw)) {
		left, name, ok := strings.Cut(strings.TrimRight(line, "\n"), "\t")
		if !ok {
			continue
		}
		if target, sym := strings.CutPrefix(left, "ref: "); sym {
			if name == "HEAD" && strings.HasPrefix(target, "refs/heads/") {
				out.Head = target
			}
			continue
		}
		if !validID(left) {
			return refsOutput{}, service.Errorf(service.Unavailable, "the remote lists %.200q at %.80q, which is no id of SHA-1, the hash of the service's copy: the service takes no remote of another hash", name, left)
		}
		if strings.HasSuffix(name, "^{}") {
			continue
		}
		if strings.HasPrefix(name, "refs/heads/") || strings.HasPrefix(name, "refs/tags/") {
			out.Refs = append(out.Refs, ref{Ref: name, ID: left})
		}
	}
	return out, nil
}

// fetchRemote fetches the remote's branches and tags into the copy, under
// the same names, and drops a ref of the copy that the remote no longer has.
func (s *Service) fetchRemote(ctx context.Context) error {
	s.fetching.Lock()
	defer s.fetching.Unlock()
	return gitTo(ctx, s.env, s.c.Copy, nil, io.Discard, "fetch", "--quiet", "--prune", "--no-write-fetch-head", s.c.Remote,
		"+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*")
}

// fetch serves Fetch.
func (s *Service) fetch(w http.ResponseWriter, r *http.Request) {
	scope, err := service.Scope(r.Context())
	if err != nil {
		service.WriteError(w, err)
		return
	}
	began := time.Now()
	rec := func(result string, wants, haves int, bytes int64, err error) {
		attrs := []any{slog.String("endpoint", "Fetch"), slog.String("realm", scope.String()),
			slog.Int("wants", wants), slog.Int("haves", haves), slog.Int64("bytes_down", bytes), slog.String("result", result)}
		if err != nil {
			attrs = append(attrs, slog.String("error", err.Error()))
		}
		s.c.Log.Info("call", append(attrs, slog.Duration("duration", time.Since(began)))...)
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.c.Timeout)
	defer cancel()
	body := &bounded{s: s, ctx: ctx, r: r.Body, max: math.MaxInt64}
	wants, haves, err := readFetch(body)
	if err == nil && len(wants) == 0 {
		err = errors.New("the body wants no object")
	}
	if err != nil {
		err = body.why(service.Errorf(service.InvalidArgument, "%v", err))
		rec("refused", len(wants), len(haves), 0, err)
		service.WriteError(w, err)
		return
	}
	ids := make([]string, len(wants))
	for i, h := range wants {
		ids[i] = h.id
	}
	lacked, err := s.lacking(ctx, s.env, ids)
	if err != nil {
		rec("failed", len(wants), len(haves), 0, err)
		service.WriteError(w, body.why(err))
		return
	}
	if lacked != "" {
		err := service.Errorf(service.NotFound, "the service's copy has no object %s; Refs fetches from the remote", lacked)
		rec("refused", len(wants), len(haves), 0, err)
		service.WriteError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	cw := &countWriter{w: w}
	if err := writeBundle(ctx, s.env, s.c.Copy, cw, wants, haves); err != nil {
		rec("failed", len(wants), len(haves), cw.n, err)
		if cw.n == 0 {
			service.WriteError(w, body.why(err))
			return
		}
		// The status is sent: a cut connection is what tells the client.
		panic(http.ErrAbortHandler)
	}
	rec("ok", len(wants), len(haves), cw.n, nil)
}

// countWriter counts the bytes that it passes on.
type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// pushOutput is the answer of Push.
type pushOutput struct {
	Refs []pushed `json:"refs"`
}

type pushed struct {
	Ref    string `json:"ref"`
	Landed bool   `json:"landed"`
	Reason string `json:"reason,omitempty"`
}

// push serves Push.
func (s *Service) push(w http.ResponseWriter, r *http.Request) {
	scope, err := service.Scope(r.Context())
	if err != nil {
		service.WriteError(w, err)
		return
	}
	began := time.Now()
	var ups []update
	rec := func(results []pushed, err error) {
		var refs []string
		for i, u := range ups {
			switch {
			case results == nil:
				refs = append(refs, u.Ref)
			case results[i].Landed:
				refs = append(refs, u.Ref+"=landed")
			default:
				refs = append(refs, u.Ref+"="+results[i].Reason)
			}
		}
		result := "ok"
		if results == nil {
			result = "refused"
		}
		attrs := []any{slog.String("endpoint", "Push"), slog.String("realm", scope.String()),
			slog.String("refs", strings.Join(refs, ",")), slog.String("result", result)}
		if err != nil {
			attrs = append(attrs, slog.String("error", err.Error()))
		}
		s.c.Log.Info("call", append(attrs, slog.Duration("duration", time.Since(began)))...)
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.c.Timeout)
	defer cancel()
	body := &bounded{s: s, ctx: ctx, r: r.Body, max: s.c.MaxPush}
	refuse := func(err error) {
		err = body.why(err)
		rec(nil, err)
		service.WriteError(w, err)
	}
	br := bufio.NewReader(body)
	ups, err = readUpdates(br)
	if err != nil {
		refuse(service.Errorf(service.InvalidArgument, "%v", err))
		return
	}
	if err := s.check(ctx, ups); err != nil {
		refuse(err)
		return
	}
	heads, prereqs, err := readBundle(br)
	if err != nil {
		refuse(service.Errorf(service.InvalidArgument, "%v", err))
		return
	}
	if lacked, err := s.lacking(ctx, s.env, prereqs); err != nil || lacked != "" {
		if err == nil {
			err = service.Errorf(service.InvalidArgument, "the service's copy lacks %s, a prerequisite of the body's bundle; Refs fetches what the remote holds", lacked)
		}
		refuse(err)
		return
	}
	news := make([]string, len(ups))
	for i, u := range ups {
		if !heads[u.New] {
			refuse(service.Errorf(service.InvalidArgument, "the body's bundle names no head %s, the NEW of %s", u.New, u.Ref))
			return
		}
		news[i] = u.New
	}
	// The pack goes into a quarantine, as git receive-pack takes a push:
	// git writes new objects in GIT_OBJECT_DIRECTORY, and reads the copy's
	// through GIT_ALTERNATE_OBJECT_DIRECTORIES. Nothing of the push enters
	// the copy, and the quarantine goes when the call ends.
	objects := filepath.Join(s.c.Copy, "objects")
	q, err := os.MkdirTemp(objects, quarantine)
	if err != nil {
		refuse(err)
		return
	}
	defer func() {
		if err := os.RemoveAll(q); err != nil {
			s.c.Log.Warn("the quarantine of a push cannot be removed", slog.String("quarantine", q), slog.String("error", err.Error()))
		}
	}()
	// The rest of the body goes to a file, and index-pack reads the file:
	// from a regular file, git index-pack refuses bytes after the pack, and
	// from a pipe it does not look past the pack's end.
	pack, err := os.CreateTemp(q, "body-")
	if err != nil {
		refuse(err)
		return
	}
	defer pack.Close()
	if _, err := io.Copy(pack, br); err != nil {
		refuse(service.Errorf(service.InvalidArgument, "the body cannot be read: %v", err))
		return
	}
	if _, err := pack.Seek(0, io.SeekStart); err != nil {
		refuse(err)
		return
	}
	env := append(slices.Clone(s.env), "GIT_OBJECT_DIRECTORY="+q, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+objects)
	if err := gitTo(ctx, env, s.c.Copy, pack, io.Discard, "index-pack", "--stdin", "--fix-thin", "--strict"); err != nil {
		refuse(service.Errorf(service.InvalidArgument, "the pack of the body's bundle cannot be taken: %v", err))
		return
	}
	if lacked, err := s.lacking(ctx, env, news); err != nil || lacked != "" {
		if err == nil {
			err = service.Errorf(service.InvalidArgument, "the bundle does not give each NEW of the body")
		}
		refuse(err)
		return
	}
	for _, u := range ups {
		if err := s.checkForward(ctx, env, u); err != nil {
			refuse(err)
			return
		}
	}
	results, detail := s.pushRemote(ctx, env, ups)
	rec(results, detail)
	b, _ := json.Marshal(pushOutput{Refs: results})
	w.Header().Set("Content-Type", "application/json")
	w.Write(append(b, '\n'))
}

// check refuses a push in which a ref is not a ref's name, is outside the
// configuration, comes twice, or would be deleted. The message names the ref.
func (s *Service) check(ctx context.Context, ups []update) error {
	if len(ups) == 0 {
		return service.Errorf(service.InvalidArgument, "the body pushes no ref")
	}
	seen := map[string]bool{}
	for _, u := range ups {
		switch {
		case !strings.HasPrefix(u.Ref, "refs/"):
			return service.Errorf(service.InvalidArgument, "%.200q is not the full name of a ref, which starts with refs/", u.Ref)
		case seen[u.Ref]:
			return service.Errorf(service.InvalidArgument, "the body pushes %s twice", u.Ref)
		case u.New == zeroID:
			return service.Errorf(service.InvalidArgument, "the service deletes no ref, and the body deletes %s", u.Ref)
		case !Allowed(s.c.Allow, u.Ref):
			allowed := "no ref"
			if len(s.c.Allow) > 0 {
				allowed = strings.Join(s.c.Allow, " ")
			}
			return service.Errorf(service.InvalidArgument, "the service pushes no ref %s: its configuration allows %s", u.Ref, allowed)
		}
		seen[u.Ref] = true
		if err := gitTo(ctx, s.env, s.c.Copy, nil, io.Discard, "check-ref-format", u.Ref); err != nil {
			return service.Errorf(service.InvalidArgument, "%.200q is not the name of a ref, by git check-ref-format", u.Ref)
		}
	}
	return nil
}

// checkForward refuses u when a pattern of ForwardOnly matches its ref, and
// NEW does not fast-forward OLD. It reads no ref of the remote: the lease on
// OLD makes the remote move the ref only while the ref holds OLD, which the
// remote compares and replaces in one step, so what holds for OLD here holds
// for what the push replaces. An OLD of zeroID is a ref that the lease lets
// the push make alone.
func (s *Service) checkForward(ctx context.Context, env []string, u update) error {
	if u.Old == zeroID || !Allowed(s.c.ForwardOnly, u.Ref) {
		return nil
	}
	refused := func(why string, args ...any) error {
		return service.Errorf(service.InvalidArgument, "the service takes a fast-forward alone of %s, by --forward-only, and %s", u.Ref, fmt.Sprintf(why, args...))
	}
	types, err := objectTypes(ctx, env, s.c.Copy, []string{u.Old, u.New})
	if err != nil {
		return err
	}
	switch {
	case types[u.Old] == "missing":
		return refused("its copy has no commit %s, the OLD of the body; Refs fetches what the remote holds", u.Old)
	// git peels a tag to its commit, and a move of the tag loses the tag
	// object.
	case types[u.Old] != "commit" || types[u.New] != "commit":
		return refused("%s or %s is no commit", u.Old, u.New)
	}
	err = gitTo(ctx, env, s.c.Copy, nil, io.Discard, "merge-base", "--is-ancestor", u.Old, u.New)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return refused("%s does not hold %s, so the push is no fast-forward", u.New, u.Old)
	}
	return err
}

// readings are the other names for which git push takes name when the remote
// has no ref of that name, by gitrevisions(7), "<refname>".
func readings(name string) []string {
	return []string{"refs/" + name, "refs/tags/" + name, "refs/heads/" + name, "refs/remotes/" + name, "refs/remotes/" + name + "/HEAD"}
}

// pushRemote pushes each update to the remote by its URL, with a lease on its
// old value, and git's environment env, and returns the result of each, in
// the order of ups. The error, for the record alone, is what git wrote when
// it failed as a whole.
func (s *Service) pushRemote(ctx context.Context, env []string, ups []update) ([]pushed, error) {
	// The push sends the refs of ups and nothing else: no tag that git
	// would follow by a setting of the copy.
	args := []string{"push", "--porcelain", "--no-follow-tags"}
	for _, u := range ups {
		old := u.Old
		if old == zeroID {
			old = ""
		}
		// With patterns of ForwardOnly, the push moves no ref but those
		// that it names. git push takes a name that the remote lacks for
		// a ref of the remote whose name ends in it, and gives a ref the
		// first lease whose name ends the ref's name, which can be that
		// of another ref of the push. A lease of no value on each such
		// reading, before the ref's own, refuses a ref that exists.
		if len(s.c.ForwardOnly) > 0 {
			for _, other := range readings(u.Ref) {
				args = append(args, "--force-with-lease="+other+":")
			}
		}
		args = append(args, "--force-with-lease="+u.Ref+":"+old)
	}
	args = append(args, s.c.Remote)
	for _, u := range ups {
		args = append(args, u.New+":"+u.Ref)
	}
	out, err := gitRun(ctx, env, s.c.Copy, nil, args...)
	status := porcelain(string(out))
	results := make([]pushed, len(ups))
	for i, u := range ups {
		st, ok := status[u.Ref]
		switch {
		case !ok && errors.Is(ctx.Err(), context.DeadlineExceeded):
			results[i] = pushed{Ref: u.Ref, Reason: fmt.Sprintf("the call passed %v, the time that the service's unit allows; the ref may have landed, and Refs says whether it did", s.c.Timeout)}
		case !ok:
			results[i] = pushed{Ref: u.Ref, Reason: "the remote cannot be reached, or refused the push; the service's record says why"}
		case st.ok:
			results[i] = pushed{Ref: u.Ref, Landed: true}
		default:
			results[i] = pushed{Ref: u.Ref, Reason: st.summary}
		}
	}
	return results, err
}

type refStatus struct {
	ok      bool
	summary string
}

// porcelain reads the output of git push --porcelain: a line
// "FLAG\tFROM:TO\tSUMMARY" for each ref, where the flag ! is a ref that did
// not land.
func porcelain(out string) map[string]refStatus {
	status := map[string]refStatus{}
	for line := range strings.Lines(out) {
		f := strings.SplitN(strings.TrimRight(line, "\n"), "\t", 3)
		if len(f) != 3 || len(f[0]) != 1 {
			continue
		}
		_, to, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		status[to] = refStatus{ok: f[0] != "!", summary: f[2]}
	}
	return status
}
