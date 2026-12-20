package bsky

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"sealab/internal/service"
)

const (
	// followCollection is the one collection that FollowRecords gives, and
	// followEnd is the first key after its keys: "0" comes after "/".
	followCollection = "app.bsky.graph.follow"
	followStart      = followCollection + "/"
	followEnd        = followCollection + "0"

	// maxRepo is the most bytes of a repository, maxBlock of one block of it,
	// and maxKept of the blocks that the service holds at once for a call.
	maxRepo  = 512 << 20
	maxBlock = 4 << 20
	maxKept  = 64 << 20
	// maxNodeLine is the most bytes of a line of the answer, and maxNodeLines
	// of all its lines: a key in the tree can be much shorter than in a line.
	maxNodeLine  = 2 << 20
	maxNodeLines = 64 << 20
	// maxRepoHead is the most bytes of the header of a repository's file.
	maxRepoHead = 64 << 10
	// maxTreeDepth is the most levels of a tree. A tree of a billion records
	// has about 15.
	maxTreeDepth = 64
	// repoTimeout bounds one request to an account's server, with its body.
	repoTimeout = 5 * time.Minute
	// documentTimeout bounds one request for the DID document of a did:web.
	documentTimeout = 10 * time.Second
	// maxSinceBody is the most bytes of the body of FollowRecords.
	maxSinceBody = 1 << 10
)

// The bounds on calls of FollowRecords at once. Each can hold maxKept bytes.
const (
	maxRepos         = 8
	maxReposPerRealm = 4
)

// cidHead is the head of the only CID that a repository uses for a record, a
// node of the tree and a commit: version 1, DAG-CBOR, SHA-256 of 32 bytes.
const cidHead = "\x01\x71\x12\x20"

const cidSize = len(cidHead) + sha256.Size

// keyOfRecord is the form of a record key in atproto's specification.
var keyOfRecord = regexp.MustCompile(`^[A-Za-z0-9._:~-]{1,512}$`)

const followRecordsDescription = "Gives the follow records of one account from the server that holds its repository, and no other record. It makes one GET of the DID document, at the directory of accounts for did:plc or at the host of a did:web, and one GET of com.atproto.sync.getRepo at the server that the document names. With since, the rev of an earlier answer, the server sends only what is new after it, which is small." +
	" The records of a repository are the leaves of a tree, and a node of it never changes: a change makes new nodes from the leaf to the root, with new names. The answer is the part of the tree that can hold follows, as a stream of JSON objects, one to a line, with the content type application/x-ndjson. A line with the member node is one node: node is its CID, and entries is what it holds, in order. An entry with key is one follow: key is its record key, and did is the account that it follows. An entry with node is a node below. The last line has the member end: commit, the CID of the commit, rev, for a later since, and root, the CID of the top node. An answer with no such line is cut." +
	" With no since the answer holds each node and each did. With since, a node or a did that it lacks is as in the earlier answers: the caller keeps the nodes, walks from root, and takes the did of a key from its own list. A follow that the walk does not reach is gone. When the caller has not kept such a node or did, it calls again with no since. An end with no root says that the server has nothing after since. It may hold commit, and when that is not the one that the caller has, the caller calls again with no since. A did of no valid form is empty." +
	" The service checks that each node and record is the one that its CID names. It does not check the signature of the commit, so it believes the server that the DID document names. It connects only to a host with a name, at port 443 with TLS, and only at a public address, and it follows no redirect. At most 8 calls run at once, and 4 for one realm path." +
	" Errors: invalid_argument for a body that does not fit the input; not_found when the directory or the host has no such document, when the document names no server that the service may call, or when the server answers with status 400 or 404, as it does for an account that is gone or not active; unavailable for another status than 200, a redirect included, when a host does not answer in full within 5 minutes or has no public address, when a bound is reached, or while the service waits after a 429, or a 503 with Retry-After: it then makes no call to that host until the time has passed; internal when the repository is above 512 MiB, makes a line above 2 MiB or an answer above 64 MiB, is not in its form, or lacks a node or a record with no since. All errors come before the first line."

type followRecordsInput struct {
	DID   string `json:"did"`
	Since string `json:"since"`
}

// followEntry is one entry of a node: a follow, or a node below. DID is nil
// when the answer does not hold the record.
type followEntry struct {
	Key  string  `json:"key,omitempty"`
	DID  *string `json:"did,omitempty"`
	Node string  `json:"node,omitempty"`
}

type followNode struct {
	Node    string        `json:"node"`
	Entries []followEntry `json:"entries"`
}

type followsEnd struct {
	Commit string `json:"commit,omitempty"`
	Rev    string `json:"rev,omitempty"`
	Root   string `json:"root,omitempty"`
}

// hostWaits are the waits that the servers of accounts ask for, one for each
// host. A wait that has passed leaves the map at the next one that begins.
type hostWaits struct {
	mu sync.Mutex
	m  map[string]*wait
}

func (h *hostWaits) of(host string, now time.Time) *wait {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, w := range h.m {
		if k != host && w.left(now) == 0 {
			delete(h.m, k)
		}
	}
	if h.m == nil {
		h.m = map[string]*wait{}
	}
	if h.m[host] == nil {
		h.m[host] = &wait{}
	}
	return h.m[host]
}

// notPublic are the ranges that netip's own tests do not name and that no
// server of an account has: the reserved ranges of IANA, and the ranges whose
// addresses hold an IPv4 address that a gateway may connect to.
var notPublic = func() (out []netip.Prefix) {
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20", "fec0::/10",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// publicAddress reports whether a is an address of the public internet. A
// stranger names the server of an account, so the service must not connect to
// its own host or network for them.
func publicAddress(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.Zone() != "" {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

var errNotPublic = errors.New("the address is not public")

// newHostClient returns the client of the servers of accounts. The dialer
// checks the address that it connects to, after the name is resolved, so a
// name that resolves to another address the second time gains nothing.
func newHostClient() *http.Client {
	d := &net.Dialer{
		Timeout: 10 * time.Second,
		ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
			if a, err := netip.ParseAddrPort(address); err != nil || a.Port() != 443 || !publicAddress(a.Addr()) {
				return errNotPublic
			}
			return nil
		},
	}
	return &http.Client{
		Timeout:       repoTimeout,
		Transport:     &http.Transport{Proxy: nil, DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true, MaxResponseHeaderBytes: maxDocument},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// hostOf reads the address of an account's server: https, and a name with a
// dot, with no other port.
func hostOf(endpoint string) (*url.URL, bool) {
	u, err := parseOrigin(strings.TrimSuffix(endpoint, "/"), "https")
	if err != nil || u.Port() != "" && u.Port() != "443" {
		return nil, false
	}
	name := strings.ToLower(u.Hostname())
	if _, err := netip.ParseAddr(name); err == nil || !strings.Contains(strings.TrimSuffix(name, "."), ".") {
		return nil, false
	}
	return &url.URL{Scheme: "https", Host: name}, true
}

// serverOf returns the address of the server in the DID document of an
// account: the entry #atproto_pds.
func serverOf(doc []byte, did string) (*url.URL, error) {
	var m map[string]any
	if json.Unmarshal(doc, &m) != nil {
		m = nil
	}
	if id, _ := m["id"].(string); id != did {
		return nil, service.Errorf(service.Internal, "the answer is no DID document of the account")
	}
	services, _ := m["service"].([]any)
	for _, e := range services {
		entry, _ := e.(map[string]any)
		if id, _ := entry["id"].(string); id != "#atproto_pds" && id != did+"#atproto_pds" {
			continue
		}
		typ, _ := entry["type"].(string)
		endpoint, _ := entry["serviceEndpoint"].(string)
		if u, ok := hostOf(endpoint); ok && typ == "AtprotoPersonalDataServer" {
			return u, nil
		}
		break
	}
	return nil, service.Errorf(service.NotFound, "the DID document of the account names no server that the service may call: an https address with a name and no other port than 443")
}

// fetch makes one GET at the host of an account, and returns the answer of
// status 200. who names the host in each message.
func (r *reader) fetch(ctx context.Context, u *url.URL, who, accept string) (*http.Response, error) {
	w := r.hostWaits.of(u.Host, r.clock())
	if err := r.refusal(ctx, w, who); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, service.Errorf(service.Internal, "the request is not valid")
	}
	req.Header.Set("Accept", accept)
	resp, err := r.hosts.Do(req)
	if err != nil {
		stateErrorType(ctx, errUpstream)
		if errors.Is(err, errNotPublic) {
			return nil, service.Errorf(service.Unavailable, "%s has no public address", who)
		}
		return nil, service.Errorf(service.Unavailable, "%s did not answer", who)
	}
	stateStatus(ctx, resp.StatusCode)
	err = r.asked(ctx, w, who, resp)
	switch {
	case err != nil:
	case resp.StatusCode == http.StatusOK:
		return resp, nil
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound:
		err = service.Errorf(service.NotFound, "%s refused the account with status %d", who, resp.StatusCode)
	default:
		stateErrorType(ctx, errUpstream)
		err = service.Errorf(service.Unavailable, "%s answered with the status %d", who, resp.StatusCode)
	}
	resp.Body.Close()
	return nil, err
}

// documentAt returns the DID document of an account, from the directory or
// from the host of a did:web.
func (r *reader) documentAt(ctx context.Context, did string) ([]byte, error) {
	name, web := strings.CutPrefix(did, "did:web:")
	if !web {
		return r.document(ctx, did)
	}
	const who = "the host of the did:web"
	u, ok := hostOf("https://" + name)
	if !ok {
		return nil, service.Errorf(service.NotFound, "the did:web names no host that the service may call")
	}
	u.Path = "/.well-known/did.json"
	ctx, cancel := context.WithTimeout(ctx, documentTimeout)
	defer cancel()
	resp, err := r.fetch(ctx, u, who, "application/did+ld+json,application/json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	doc, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	if err != nil {
		stateErrorType(ctx, errUpstream)
		return nil, service.Errorf(service.Unavailable, "%s did not answer in full", who)
	}
	if len(doc) > maxDocument {
		return nil, service.Errorf(service.Internal, "the answer of %s is above 64 KiB", who)
	}
	return doc, nil
}

// followRepo is the part of a repository that FollowRecords needs: the commit, the
// nodes of the tree as they came, and the account of each follow, by CID.
type followRepo struct {
	root    link
	commit  []byte
	nodes   map[link][]byte
	follows map[link]string
}

var (
	errForm = errors.New("the repository is not in its form")
	errSize = errors.New("the repository is above its bound")
)

// counted reads at most left bytes, and then fails with errSize.
type counted struct {
	r    io.Reader
	left int64
}

func (c *counted) Read(p []byte) (int, error) {
	if c.left <= 0 {
		// The file may end exactly at the bound.
		var one [1]byte
		if n, err := c.r.Read(one[:]); n == 0 {
			return 0, err
		}
		return 0, errSize
	}
	n, err := c.r.Read(p[:min(int64(len(p)), c.left)])
	c.left -= int64(n)
	return n, err
}

// size reads the length of a part of the file, at most most. io.EOF means that
// the file ends before the part.
func size(b *bufio.Reader, most int) (int, error) {
	n := 0
	// Four bytes hold each length up to the bounds of this file.
	for i := range 4 {
		c, err := b.ReadByte()
		if errors.Is(err, io.EOF) && i > 0 {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, err
		}
		n |= int(c&0x7f) << (7 * i)
		if c < 0x80 {
			if n == 0 || n > most {
				return 0, errForm
			}
			return n, nil
		}
	}
	return 0, errForm
}

// part reads n bytes into buf, which it grows as the bytes come.
func part(b *bufio.Reader, buf *bytes.Buffer, n int) error {
	buf.Reset()
	if _, err := io.CopyN(buf, b, int64(n)); errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	} else if err != nil {
		return err
	}
	return nil
}

// readRepo reads the file of a repository (CAR, version 1) and keeps the
// blocks that FollowRecords needs. The other blocks, such as posts, pass
// through one buffer and stay nowhere.
func readRepo(in io.Reader) (*followRepo, error) {
	b := bufio.NewReaderSize(in, 64<<10)
	n, err := size(b, maxRepoHead)
	if errors.Is(err, io.EOF) {
		// A server sends no byte when it has nothing after since.
		return &followRepo{}, nil
	} else if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := part(b, &buf, n); err != nil {
		return nil, err
	}
	head, _ := decodeCBOR(buf.Bytes())
	m, _ := head.(map[string]any)
	roots, _ := m["roots"].([]any)
	if v, _ := m["version"].(uint64); v != 1 || len(roots) == 0 {
		return nil, errForm
	}
	p := &followRepo{nodes: map[link][]byte{}, follows: map[link]string{}}
	if p.root, _ = roots[0].(link); !strings.HasPrefix(string(p.root), cidHead) || len(p.root) != cidSize {
		return nil, errForm
	}
	// The first bytes of a node: a map of two members, the first one "e".
	nodeHead := []byte{0xa2, 0x61, 'e'}
	typ := append([]byte{0x60 | byte(len(followCollection))}, followCollection...)
	kept := 0
	for {
		n, err := size(b, maxBlock+cidSize)
		if errors.Is(err, io.EOF) {
			return p, nil
		} else if err != nil {
			return nil, err
		}
		if err := part(b, &buf, n); err != nil {
			return nil, err
		}
		if !bytes.HasPrefix(buf.Bytes(), []byte(cidHead)) || n < cidSize {
			continue
		}
		cid, data := link(buf.Bytes()[:cidSize]), buf.Bytes()[cidSize:]
		isCommit, isNode := cid == p.root, bytes.HasPrefix(data, nodeHead)
		if !isCommit && !isNode && !bytes.Contains(data, typ) {
			continue
		}
		if sum := sha256.Sum256(data); string(sum[:]) != string(cid[len(cidHead):]) {
			return nil, errForm
		}
		switch {
		case isCommit:
			p.commit = bytes.Clone(data)
		case isNode:
			if kept += len(data) + cidSize; kept > maxKept {
				return nil, errSize
			}
			p.nodes[cid] = bytes.Clone(data)
		default:
			v, err := decodeCBOR(data)
			rec, _ := v.(map[string]any)
			// A post may hold the name of the collection in a member.
			if t, _ := rec["$type"].(string); err != nil || t != followCollection {
				continue
			}
			did, _ := rec["subject"].(string)
			if !didRE.MatchString(did) {
				did = ""
			}
			if kept += len(did) + cidSize; kept > maxKept {
				return nil, errSize
			}
			p.follows[cid] = did
		}
	}
}

// name gives the CID in the form that atproto uses in a text.
func (l link) name() string {
	return "b" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(l)))
}

// treeEntry is one entry of a node as the repository has it.
type treeEntry struct {
	key    string
	record link
	after  link
}

// nodeOf reads a node: the link of the node before its first entry, or "", and
// its entries with their whole keys.
func nodeOf(data []byte) (before link, out []treeEntry, err error) {
	v, err := decodeCBOR(data)
	if err != nil {
		return "", nil, errForm
	}
	m, _ := v.(map[string]any)
	entries, ok := m["e"].([]any)
	if before, err = linkOrNone(m["l"]); err != nil || !ok {
		return "", nil, errForm
	}
	last := ""
	for _, e := range entries {
		m, _ := e.(map[string]any)
		p, ok1 := m["p"].(uint64)
		k, ok2 := m["k"].([]byte)
		rec, ok3 := m["v"].(link)
		after, err := linkOrNone(m["t"])
		if !ok1 || !ok2 || !ok3 || err != nil || p > uint64(len(last)) {
			return "", nil, errForm
		}
		last = last[:p] + string(k)
		// atproto bounds a collection and a key, so this bounds what the
		// shared prefixes of a node can grow to.
		if len(last) > 1024 {
			return "", nil, errForm
		}
		out = append(out, treeEntry{last, rec, after})
	}
	return before, out, nil
}

func linkOrNone(v any) (link, error) {
	if v == nil {
		return "", nil
	}
	if l, ok := v.(link); ok && len(l) == cidSize && strings.HasPrefix(string(l), cidHead) {
		return l, nil
	}
	return "", errForm
}

// followNodes walks the tree from root and gives the line of each node that the
// repository holds and that can hold a follow. whole says that each one must be there.
func (p *followRepo) followNodes(root link, whole bool) ([]json.RawMessage, error) {
	var out []json.RawMessage
	total := 0
	seen := map[link]bool{}
	// Each key below a node is above lo and below hi. An hi of "" is no bound.
	var walk func(at link, lo, hi string, depth int) error
	walk = func(at link, lo, hi string, depth int) error {
		data, ok := p.nodes[at]
		if !ok && !whole {
			return nil
		}
		// A tree holds no node twice.
		if !ok || seen[at] || depth > maxTreeDepth {
			return errForm
		}
		seen[at] = true
		before, entries, err := nodeOf(data)
		if err != nil {
			return err
		}
		n := followNode{Node: at.name(), Entries: []followEntry{}}
		type below struct {
			at     link
			lo, hi string
		}
		var todo []below
		child := func(at link, lo, hi string) {
			if at != "" && lo < followEnd && (hi == "" || hi > followStart) {
				n.Entries = append(n.Entries, followEntry{Node: at.name()})
				todo = append(todo, below{at, lo, hi})
			}
		}
		next := func(i int) string {
			if i < len(entries) {
				return entries[i].key
			}
			return hi
		}
		child(before, lo, next(0))
		for i, e := range entries {
			if e.key <= lo || hi != "" && e.key >= hi {
				return errForm
			}
			lo = e.key
			if key, ok := strings.CutPrefix(e.key, followStart); ok && keyOfRecord.MatchString(key) {
				f := followEntry{Key: key}
				if did, ok := p.follows[e.record]; ok {
					f.DID = &did
				} else if whole {
					return errForm
				}
				n.Entries = append(n.Entries, f)
			}
			child(e.after, e.key, next(i+1))
		}
		line, err := json.Marshal(n)
		if err != nil {
			return err
		}
		if total += len(line) + 1; len(line) > maxNodeLine || total > maxNodeLines {
			return errSize
		}
		out = append(out, line)
		for _, b := range todo {
			if err := walk(b.at, b.lo, b.hi, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root, "", "", 0); err != nil {
		return nil, err
	}
	return out, nil
}

// answerFor gives the nodes and the end of the answer.
func (p *followRepo) answerFor(did string, whole bool) ([]json.RawMessage, followsEnd, error) {
	if p.root == "" && !whole {
		return nil, followsEnd{}, nil
	}
	end := followsEnd{Commit: p.root.name()}
	if p.commit == nil {
		if whole || len(p.nodes) > 0 {
			return nil, end, errForm
		}
		return nil, end, nil
	}
	v, err := decodeCBOR(p.commit)
	m, _ := v.(map[string]any)
	who, _ := m["did"].(string)
	rev, _ := m["rev"].(string)
	root, _ := m["data"].(link)
	if err != nil || who != did || !keyForm.MatchString(rev) || len(root) != cidSize {
		return nil, end, errForm
	}
	if _, ok := p.nodes[root]; !ok && whole {
		return nil, end, errForm
	}
	nodes, err := p.followNodes(root, whole)
	end.Rev, end.Root = rev, root.name()
	return nodes, end, err
}

// repoOf gets the repository of an account from its server.
func (r *reader) repoOf(ctx context.Context, in followRecordsInput) (*followRepo, error) {
	const who = "the account's server"
	doc, err := r.documentAt(ctx, in.DID)
	if err != nil {
		return nil, err
	}
	u, err := serverOf(doc, in.DID)
	if err != nil {
		return nil, err
	}
	u.Path = "/xrpc/com.atproto.sync.getRepo"
	q := url.Values{"did": {in.DID}}
	if in.Since != "" {
		q.Set("since", in.Since)
	}
	u.RawQuery = q.Encode()
	resp, err := r.fetch(ctx, u, who, "application/vnd.ipld.car")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	p, err := readRepo(&counted{resp.Body, maxRepo})
	if err != nil {
		return nil, repoError(ctx, err)
	}
	return p, nil
}

// repoError is the error of a call whose repository cannot serve.
func repoError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, errForm):
		return service.Errorf(service.Internal, "the repository that the account's server sent is not in its form, or lacks a part")
	case errors.Is(err, errSize):
		return service.Errorf(service.Internal, "the repository that the account's server sent is above the bound of the service")
	}
	stateErrorType(ctx, errUpstream)
	return service.Errorf(service.Unavailable, "the account's server did not answer in full")
}

// followRecordsBody reads and checks the body of FollowRecords.
func followRecordsBody(body io.Reader) (in followRecordsInput, err error) {
	data, err := io.ReadAll(io.LimitReader(body, maxSinceBody+1))
	if err != nil || len(data) > maxSinceBody {
		return in, service.Errorf(service.InvalidArgument, "the body is not a JSON object of at most %d bytes", maxSinceBody)
	}
	if err := service.Decode(data, &in); err != nil {
		return in, err
	}
	if !didRE.MatchString(in.DID) {
		return in, service.Errorf(service.InvalidArgument, "did must have the form did:plc:IDENTIFIER, with 24 characters of base32 in lower case for IDENTIFIER, or did:web:HOST")
	}
	if in.Since != "" && !keyForm.MatchString(in.Since) {
		return in, service.Errorf(service.InvalidArgument, "since must be the rev of an earlier answer, 13 characters of base32 in lower case")
	}
	return in, nil
}

// followRecords serves FollowRecords.
func (r *reader) followRecords(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	scope, err := service.Scope(ctx)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	in, err := followRecordsBody(req.Body)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	release, bound := r.repos.admit(scope.String(), maxRepos, maxReposPerRealm)
	if release == nil {
		stateErrorType(ctx, errBound)
		service.WriteError(w, service.Errorf(service.Unavailable, "the service has reached its bound of %s", bound))
		return
	}
	defer release()
	p, err := r.repoOf(ctx, in)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	nodes, end, err := p.answerFor(in.DID, in.Since == "")
	if err != nil {
		service.WriteError(w, repoError(ctx, err))
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	out := bufio.NewWriter(w)
	enc := json.NewEncoder(out)
	for _, n := range nodes {
		if enc.Encode(n) != nil {
			return
		}
	}
	if enc.Encode(map[string]followsEnd{"end": end}) == nil {
		out.Flush()
	}
}

// followRecordsEndpoint is the endpoint FollowRecords, which Bluesky alone has.
func (r *reader) followRecordsEndpoint() service.Endpoint {
	return service.Endpoint{Name: "FollowRecords", Description: followRecordsDescription, Call: service.Stream(http.HandlerFunc(r.followRecords))}
}
