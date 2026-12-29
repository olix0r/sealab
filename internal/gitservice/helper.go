package gitservice

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// HelperName is the name under which git runs the helper, for a remote whose
// URL is sealab::NAME.
const HelperName = "git-remote-sealab"

// Helper is the helper of git for a remote sealab::NAME: it speaks git's
// protocol of a remote helper, gitremote-helpers(7), on in and out, and calls
// the realm's path /NAME on the realm socket Socket. git runs it in the
// repository, with GIT_DIR set.
type Helper struct {
	// Name is the realm's path of the git service, with or without its first
	// "/": the URL after "sealab::", such as git/sealab for /git/sealab.
	Name string
	// Socket is the realm socket.
	Socket string
	// GitDir is the repository of git, from GIT_DIR.
	GitDir string
	// Env is the environment of each git command that the helper runs.
	Env []string

	client *http.Client
	// listed is the remote's refs by the last list.
	listed map[string]string
	// leases are the old values that git gave with "option cas".
	leases map[string]string
}

// Run answers git's commands on in, on out, until a blank line or the end of
// in.
func (h *Helper) Run(ctx context.Context, in io.Reader, out io.Writer) error {
	name := strings.TrimPrefix(h.Name, "/")
	if _, err := paths.Parse("/" + name); err != nil {
		return fmt.Errorf("the URL sealab::%s does not name a service: it is sealab::NAME, where NAME is a path that this realm holds, such as sealab::git or sealab::git/NAME", h.Name)
	}
	h.Name = name
	h.client = &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", h.Socket)
			},
			DisableCompression: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if connectclient.Enabled(lastOf(h.Env, connectclient.SwitchEnv)) {
		h.client.Transport = connectclient.New(h.Socket, lastOf(h.Env, service.TraceEnv))
	}
	h.leases = map[string]string{}
	br := bufio.NewReader(in)
	bw := bufio.NewWriter(out)
	for {
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			return nil
		}
		if err := h.command(ctx, line, br, bw); err != nil {
			return err
		}
		if err := bw.Flush(); err != nil {
			return err
		}
	}
}

func (h *Helper) command(ctx context.Context, line string, br *bufio.Reader, bw *bufio.Writer) error {
	verb, arg, _ := strings.Cut(line, " ")
	switch verb {
	case "capabilities":
		bw.WriteString("fetch\npush\noption\n\n")
	case "option":
		name, value, _ := strings.Cut(arg, " ")
		switch name {
		case "cas":
			ref, old, ok := strings.Cut(value, ":")
			if !ok || !validID(old) {
				fmt.Fprintf(bw, "error the lease %q is not REF:ID, with an id of SHA-1 of 40 digits\n", value)
				return nil
			}
			h.leases[ref] = old
			bw.WriteString("ok\n")
		case "progress", "verbosity", "followtags":
			// The helper prints no progress, and fetches each tag that
			// git asks for.
			bw.WriteString("ok\n")
		default:
			bw.WriteString("unsupported\n")
		}
	case "list":
		return h.list(ctx, bw)
	case "fetch":
		lines, err := batch(line, br)
		if err != nil {
			return err
		}
		if err := h.fetch(ctx, lines); err != nil {
			return err
		}
		bw.WriteString("\n")
	case "push":
		lines, err := batch(line, br)
		if err != nil {
			return err
		}
		return h.push(ctx, lines, bw)
	default:
		return fmt.Errorf("git asked for %q, which this helper does not do", line)
	}
	return nil
}

// batch reads the rest of a batch of commands that starts with first, up to
// its blank line, and returns the arguments of the commands of its verb.
// A command of another verb in the batch is an error. git sends each option
// of a push, such as a lease of jj's, before the batch, and Helper.command
// takes it there.
func batch(first string, br *bufio.Reader) ([]string, error) {
	verb, arg, _ := strings.Cut(first, " ")
	args := []string{arg}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("git ended the batch of %s before its blank line", verb)
		}
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			return args, nil
		}
		v, a, _ := strings.Cut(line, " ")
		if v != verb {
			return nil, fmt.Errorf("git sent %q in a batch of %s", line, verb)
		}
		args = append(args, a)
	}
}

// list answers list and "list for-push" with the answer of Refs. git reads
// the answer by its lines and spaces, so the helper checks the whole answer
// before it prints its first line: each id is one of SHA-1, each name is of
// a branch or a tag that git takes, no name comes twice, and HEAD names a
// branch of the list.
func (h *Helper) list(ctx context.Context, bw *bufio.Writer) error {
	var out refsOutput
	if err := h.call(ctx, "Refs", strings.NewReader("{}"), func(r io.Reader) error {
		return json.NewDecoder(io.LimitReader(r, connectclient.MaxLargeAnswer)).Decode(&out)
	}); err != nil {
		return err
	}
	h.listed = map[string]string{}
	for _, r := range out.Refs {
		switch {
		case !validID(r.ID):
			return fmt.Errorf("%s/Refs lists %.80q at %.80q, which is not an object id of SHA-1", h.Name, r.Ref, r.ID)
		case !validRef(r.Ref):
			return fmt.Errorf("%s/Refs lists %.80q, which is not the name of a branch or a tag", h.Name, r.Ref)
		case h.listed[r.Ref] != "":
			return fmt.Errorf("%s/Refs lists %s twice", h.Name, r.Ref)
		}
		h.listed[r.Ref] = r.ID
	}
	if _, ok := h.listed[out.Head]; out.Head != "" && (!ok || !strings.HasPrefix(out.Head, "refs/heads/")) {
		return fmt.Errorf("%s/Refs gives the HEAD %.80q, which is no branch that it lists", h.Name, out.Head)
	}
	for _, r := range out.Refs {
		fmt.Fprintf(bw, "%s %s\n", r.ID, r.Ref)
	}
	if out.Head != "" {
		fmt.Fprintf(bw, "@%s HEAD\n", out.Head)
	}
	bw.WriteString("\n")
	return nil
}

// fetch calls Fetch for the objects of lines, "ID NAME" each, takes the
// bundle into the repository, and checks that the repository holds each
// object and all that it reaches. Its haves are the commits of the
// repository's refs.
func (h *Helper) fetch(ctx context.Context, lines []string) error {
	var wants []head
	seen := map[string]bool{}
	for _, l := range lines {
		id, name, _ := strings.Cut(l, " ")
		if !validID(id) {
			return fmt.Errorf("git asked to fetch %q, which is not an object id", id)
		}
		if !seen[id] {
			seen[id] = true
			wants = append(wants, head{id, name})
		}
	}
	haves, err := h.localCommits(ctx)
	if err != nil {
		return err
	}
	var body bytes.Buffer
	writeFetch(&body, wants, haves)
	if err := h.call(ctx, "Fetch", &body, func(r io.Reader) error {
		// git 2.39 reads no bundle from "-".
		return gitTo(ctx, h.Env, h.GitDir, r, io.Discard, "bundle", "unbundle", "/dev/stdin")
	}); err != nil {
		return err
	}
	// git's own check of a fetch: each want reaches, down to what the
	// repository's refs reach, no object that the repository lacks.
	var ids strings.Builder
	for _, w := range wants {
		fmt.Fprintln(&ids, w.id)
	}
	if err := gitTo(ctx, h.Env, h.GitDir, strings.NewReader(ids.String()), io.Discard, "rev-list", "--objects", "--stdin", "--not", "--all", "--quiet"); err != nil {
		return fmt.Errorf("%s/Fetch gave a bundle that lacks an object of the fetch: %v", h.Name, err)
	}
	return nil
}

// localCommits returns the commits that the repository's refs hold, each
// once.
func (h *Helper) localCommits(ctx context.Context) ([]string, error) {
	out, err := gitRun(ctx, h.Env, h.GitDir, nil, "for-each-ref", "--format=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	var ids []string
	for line := range strings.Lines(string(out)) {
		id, typ, _ := strings.Cut(strings.TrimSpace(line), " ")
		if typ == "commit" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// push calls Push for the refspecs of specs, "[+]SRC:DST" each, and answers
// "ok DST" or "error DST WHY" for each, and a blank line.
//
// The old value of each ref is the lease that git gave, else the value of
// the last list, else none. git has already refused a push that is no fast
// forward and has no +, and a lease that differs from the list; the service's
// own lease stops a ref that moved at the remote since the list.
func (h *Helper) push(ctx context.Context, specs []string, bw *bufio.Writer) error {
	var ups []update
	var heads []head
	for _, spec := range specs {
		src, dst, ok := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
		if !ok {
			return fmt.Errorf("git asked to push %q, which is not SRC:DST", spec)
		}
		if src == "" {
			fmt.Fprintf(bw, "error %s the git service deletes no ref\n", dst)
			continue
		}
		out, err := gitRun(ctx, h.Env, h.GitDir, nil, "rev-parse", "--verify", "--end-of-options", src)
		if err != nil {
			return fmt.Errorf("cannot read %s: %w", src, err)
		}
		id := strings.TrimSpace(string(out))
		old, ok := h.leases[dst]
		if !ok {
			old, ok = h.listed[dst]
		}
		if !ok {
			old = zeroID
		}
		ups = append(ups, update{Old: old, New: id, Ref: dst})
		heads = append(heads, head{id, dst})
	}
	if len(ups) == 0 {
		bw.WriteString("\n")
		return nil
	}
	var haves []string
	for _, id := range h.listed {
		haves = append(haves, id)
	}
	slices.Sort(haves)
	pr, pw := io.Pipe()
	go func() {
		err := writeUpdates(pw, ups)
		if err == nil {
			err = writeBundle(ctx, h.Env, h.GitDir, pw, heads, haves)
		}
		pw.CloseWithError(err)
	}()
	var out pushOutput
	err := h.call(ctx, "Push", pr, func(r io.Reader) error {
		return json.NewDecoder(io.LimitReader(r, connectclient.MaxAnswer)).Decode(&out)
	})
	pr.Close()
	var refused *service.Error
	if errors.As(err, &refused) && refused.Code == service.InvalidArgument {
		// The service refused the whole push: each ref says why.
		for _, u := range ups {
			fmt.Fprintf(bw, "error %s %s\n", u.Ref, quote(refused.Message))
		}
		bw.WriteString("\n")
		return nil
	}
	if err != nil {
		return err
	}
	results := map[string]pushed{}
	for _, p := range out.Refs {
		results[p.Ref] = p
	}
	for _, u := range ups {
		p, ok := results[u.Ref]
		switch {
		case !ok:
			fmt.Fprintf(bw, "error %s the service did not say whether it landed\n", u.Ref)
		case p.Landed:
			fmt.Fprintf(bw, "ok %s\n", u.Ref)
		default:
			fmt.Fprintf(bw, "error %s %s\n", u.Ref, quote(p.Reason))
		}
	}
	bw.WriteString("\n")
	return nil
}

// quote makes why one line: git reads a reason that holds a newline only in
// quotes of C's style.
func quote(why string) string {
	return strings.Join(strings.Fields(why), " ")
}

// call posts body to the endpoint of the realm's name, and passes the answer
// of 200 to read. Any other answer is an error: a *service.Error when it is
// in the shape of the realm contract.
func (h *Helper) call(ctx context.Context, endpoint string, body io.Reader, read func(io.Reader) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab/"+h.Name+"/"+endpoint, body)
	if err != nil {
		return err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach the realm socket %s: %w", h.Socket, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		if err := read(resp.Body); err != nil {
			return fmt.Errorf("%s/%s: %w", h.Name, endpoint, err)
		}
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, connectclient.MaxErrorBody))
	e := connectclient.DecodeError(raw)
	if e == nil {
		return fmt.Errorf("%s/%s answered status %d", h.Name, endpoint, resp.StatusCode)
	}
	if e.Code == service.NotFound && endpoint == "Refs" {
		return h.explain(ctx, e)
	}
	return e
}

// explain says why Refs was not found: the realm holds no name h.Name, or a
// name of a service that is not of Protocol.
func (h *Helper) explain(ctx context.Context, notFound *service.Error) error {
	// A bind takes a path of two parts or more with its "/" alone.
	left := h.Name
	if strings.Contains(left, "/") {
		left = "/" + left
	}
	bind := fmt.Sprintf("the maker of this realm binds %[1]s to a service of the protocol %[2]s: sealab realm bind REALM --bind %[1]s=SOURCE; `sealab realm show` shows what this realm holds", left, Protocol)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://sealab/", nil)
	if err != nil {
		return err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return notFound
	}
	defer resp.Body.Close()
	var root struct {
		Services []struct {
			Service  string `json:"service"`
			Protocol string `json:"protocol"`
		} `json:"services"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, connectclient.MaxAnswer)).Decode(&root) != nil {
		return notFound
	}
	for _, s := range root.Services {
		if strings.TrimPrefix(s.Service, "/") == h.Name {
			if s.Protocol == Protocol {
				return notFound
			}
			return fmt.Errorf("this realm's name %s leads to a service of the protocol %q, and the helper speaks %s: %s", h.Name, s.Protocol, Protocol, bind)
		}
	}
	return fmt.Errorf("this realm holds no name %s, which the remote sealab::%s calls: %s", h.Name, h.Name, bind)
}

// lastOf returns the value of the variable key in env, the last one when it is
// there twice, or "" when it is not there.
func lastOf(env []string, key string) string {
	value := ""
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, key+"="); ok {
			value = v
		}
	}
	return value
}

// HelperMain runs the helper as git runs it: args are the remote's name and
// its URL after "sealab::", gitDir is GIT_DIR, and env is the environment of
// the helper's own git. It returns the exit status.
func HelperMain(args []string, socket, gitDir string, env []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintf(stderr, "%s: git runs this helper for a remote sealab::NAME, with the remote's name and NAME\n", HelperName)
		return 2
	}
	if gitDir == "" {
		fmt.Fprintf(stderr, "%s: GIT_DIR is not set: git runs this helper in a repository\n", HelperName)
		return 2
	}
	h := &Helper{Name: args[1], Socket: socket, GitDir: gitDir, Env: env}
	if err := h.Run(context.Background(), stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", HelperName, err)
		return 1
	}
	return 0
}
