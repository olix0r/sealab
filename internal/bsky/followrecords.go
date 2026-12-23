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

	"tangled.org/olix0r.net/sealab/internal/service"
)

const (
	// followCollection is the one collection that FollowRecords gives, and
	// followEnd is the first key after its keys: "0" comes after "/".
	followCollection = "app.bsky.graph.follow"
	followStart      = followCollection + "/"
	followEnd        = followCollection + "0"
	// blockCollection is the collection that FollowRecords gives too when the
	// caller asks for blocks.
	blockCollection = "app.bsky.graph.block"
	blockStart      = blockCollection + "/"
	blockEnd        = blockCollection + "0"

	// maxRepo is the most bytes of a repository, and maxBlock of one block.
	maxRepo  = 512 << 20
	maxBlock = 4 << 20
	// maxUsed is the most bytes of a commit, a node or a follow record. A block
	// above it counts as one that is not there.
	maxUsed = 256 << 10
	// maxKept is the most bytes that a call keeps at once, with its answer,
	// beyond one block. blockCost is what a block costs in a map beyond its
	// own bytes, and bareCost what the hash of a bare leaf costs.
	maxKept   = 64 << 20
	blockCost = 200
	bareCost  = 100
	// maxNodeLine is the most bytes of a line of the answer.
	maxNodeLine = 2 << 20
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

// The bounds on calls of FollowRecords at once. Each can keep maxKept bytes.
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

const followRecordsDescription = "Gives the follow records of one account from the server that holds its repository, and with blocks its block records, and no other record. It makes one GET of the DID document, at the directory of accounts for did:plc or at the host of a did:web, and one GET of com.atproto.sync.getRepo at the server that the document names. With since, the rev of an earlier answer, the server sends only what is new after it, which is small." +
	" The records of a repository are the leaves of a tree, and a node of it never changes: a change makes new nodes from the leaf to the root, with new names. The answer is the part of the tree that can hold follows, as a stream of JSON objects, one to a line, with the content type application/x-ndjson. A line with the member node is one node: node is its CID, and entries is what it holds, in order. An entry with key is one follow: key is its record key, record is the CID of the record, and did is the account that it follows. With blocks true in the body, the answer also gives each block of the account, as an entry with block true, and the nodes that can hold one. An entry with node is a node below. The last line has the member end: commit, the CID of the commit, rev, for a later since, and root, the CID of the top node. An answer with no such line is cut." +
	" With no since the answer holds each node and each did. With since, a node or a did that it lacks is one that the caller may have: the caller keeps the nodes and the did of each record, walks from root, and takes a did that the answer lacks by the record, and never by the key. A follow that the walk does not reach is gone. When the caller has not kept such a node or record, it calls again with no since. An end with no root says that the server sent nothing new. The list of the caller then stands only when commit is there and is the one that the caller has, and else it calls again with no since. A did of no valid form is empty." +
	" The service checks that each node and record is the one that its CID names. It does not check the signature of the commit, so it believes the server that the DID document names. It connects only to a host with a name, at port 443 with TLS, and only at a public address, and it follows no redirect. At most 8 calls run at once, and 4 for one realm path." +
	" Errors: invalid_argument for a body that does not fit the input; not_found when the directory or the host has no such document, when the document names no server that the service may call, or when the server answers with status 400 or 404, as it does for an account that is gone or not active; unavailable for another status than 200, a redirect included, when a host does not answer in full within 5 minutes or has no public address, when a bound is reached, or while the service waits after a 429, or a 503 with Retry-After: it then makes no call to that host until the time has passed; internal when the repository is above 512 MiB, makes a line above 2 MiB, needs more than 64 MiB of memory, is not in its form, or with no since lacks a node or a follow record. All errors come before the first line."

type followRecordsInput struct {
	DID    string `json:"did"`
	Since  string `json:"since"`
	Blocks bool   `json:"blocks"`
}

// followEntry is one entry of a node: a follow, or a node below. DID is nil
// when the server did not send the record. The record of a key can be one that
// the server left out because another key had it, so only Record, and not Key,
// tells the caller which account it is.
type followEntry struct {
	Key    string  `json:"key,omitempty"`
	Record string  `json:"record,omitempty"`
	DID    *string `json:"did,omitempty"`
	Node   string  `json:"node,omitempty"`
	Block  bool    `json:"block,omitempty"`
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

// maxHostWaits is the most waits of hosts: a stranger can name any number of
// hosts that ask for one.
const maxHostWaits = 1024

// hostWaits are the waits that the servers of accounts ask for, one for each
// host that asked.
type hostWaits struct {
	mu sync.Mutex
	m  map[string]*wait
}

// of returns the wait of a host, which is a new one when the host asked for
// none.
func (h *hostWaits) of(host string) *wait {
	h.mu.Lock()
	defer h.mu.Unlock()
	if w := h.m[host]; w != nil {
		return w
	}
	return &wait{}
}

// keep keeps the wait of a host, and drops the waits that have passed. At the
// bound it drops one that has not: the host then gets one request too early.
func (h *hostWaits) keep(host string, w *wait, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.m == nil {
		h.m = map[string]*wait{}
	}
	if len(h.m) >= maxHostWaits {
		for k, w := range h.m {
			if w.left(now) == 0 {
				delete(h.m, k)
			}
		}
	}
	for k := range h.m {
		if len(h.m) < maxHostWaits {
			break
		}
		delete(h.m, k)
	}
	h.m[host] = w
}

// globalIPv6 is the one range of IPv6 that IANA gives to the public internet.
var globalIPv6 = netip.MustParsePrefix("2000::/3")

// notPublic are the ranges that netip's own tests do not name and that no
// server of an account has: the reserved ranges of IPv4 and of globalIPv6, and
// the ranges whose addresses hold an IPv4 address that a gateway may connect to.
var notPublic = func() (out []netip.Prefix) {
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// publicAddress reports whether a is an address of the public internet. A
// stranger names the server of an account, so the service must not connect to
// its own host or network for them.
func publicAddress(a netip.Addr) bool {
	if a.Zone() != "" {
		return false
	}
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.Is6() && !globalIPv6.Contains(a) {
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
	// A name with a dot at its end is the same name.
	name := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if _, err := netip.ParseAddr(name); err == nil || !strings.Contains(name, ".") || strings.HasSuffix(name, ".") {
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
// status 200. who names the host in each message. It states each status but 200:
// the caller states that one when this request decides the call.
func (r *reader) fetch(ctx context.Context, u *url.URL, who, accept string) (*http.Response, error) {
	w := r.hostWaits.of(u.Host)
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
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	stateStatus(ctx, resp.StatusCode)
	err = r.asked(ctx, w, who, resp)
	switch {
	case err != nil:
		r.hostWaits.keep(u.Host, w, r.clock())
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
// from the host of a did:web. It states the status 200 only with an error.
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
		stateStatus(ctx, resp.StatusCode)
		stateErrorType(ctx, errUpstream)
		return nil, service.Errorf(service.Unavailable, "%s did not answer in full", who)
	}
	if len(doc) > maxDocument {
		stateStatus(ctx, resp.StatusCode)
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
	// blocks says that the caller asks for blocks too, and blocked holds the
	// account of each block record, by CID.
	blocks  bool
	blocked map[link]string
	// bare are the hashes of the leaves that hold no follow, which are most
	// nodes of a repository. The answer needs no more of such a node.
	bare map[[sha256.Size]byte]struct{}
	// kept is about the bytes that the call keeps.
	kept int
}

// keep counts n bytes that the call keeps.
func (p *followRepo) keep(n int) error {
	if p.kept += n; p.kept > maxKept {
		return errSize
	}
	return nil
}

// bareNode is a node with no entry: the line of a bare leaf is the line of this
// one, with its own name.
const bareNode = "\xa2\x61e\x80\x61l" + cborNull

// errNotBare ends the read of a node that is no bare leaf.
var errNotBare = errors.New("the node is no bare leaf")

// wantsKey reports whether a key is one of a record that the answer gives.
func (p *followRepo) wantsKey(key []byte) bool {
	return bytes.HasPrefix(key, []byte(followStart)) || p.blocks && bytes.HasPrefix(key, []byte(blockStart))
}

// wantsRange reports whether the keys above lo and below hi can hold a record
// that the answer gives. An hi of "" is no bound.
func (p *followRepo) wantsRange(lo, hi string) bool {
	in := func(start, end string) bool { return lo < end && (hi == "" || hi > start) }
	return in(followStart, followEnd) || p.blocks && in(blockStart, blockEnd)
}

// isBare reports whether a node has no node below it and no key of a record
// that the answer gives.
func (p *followRepo) isBare(node []byte) bool {
	return eachEntry(node, func(before []byte) error {
		if before != nil {
			return errNotBare
		}
		return nil
	}, func(key, _, after []byte) error {
		if after != nil || p.wantsKey(key) {
			return errNotBare
		}
		return nil
	}) == nil
}

// keepNode keeps a node, or its hash alone when it is a bare leaf.
func (p *followRepo) keepNode(cid link, data []byte) error {
	if p.isBare(data) {
		p.bare[[sha256.Size]byte([]byte(cid[len(cidHead):]))] = struct{}{}
		return p.keep(bareCost)
	}
	p.nodes[cid] = bytes.Clone(data)
	return p.keep(len(data) + blockCost)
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
func readRepo(in io.Reader, blocks bool) (*followRepo, error) {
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
	p := &followRepo{nodes: map[link][]byte{}, follows: map[link]string{}, blocks: blocks, blocked: map[link]string{}, bare: map[[sha256.Size]byte]struct{}{}}
	if p.root, err = rootOf(buf.Bytes()); err != nil {
		return nil, err
	}
	// The first bytes of a node: a map of two members, the first one "e".
	nodeHead := []byte{0xa2, 0x61, 'e'}
	typ := append([]byte{0x60 | byte(len(followCollection))}, followCollection...)
	blockTyp := append([]byte{0x60 | byte(len(blockCollection))}, blockCollection...)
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
		if !bytes.HasPrefix(buf.Bytes(), []byte(cidHead)) || n < cidSize || n > maxUsed+cidSize {
			continue
		}
		cid, data := buf.Bytes()[:cidSize], buf.Bytes()[cidSize:]
		isCommit, isNode := string(cid) == string(p.root), bytes.HasPrefix(data, nodeHead)
		if !isCommit && !isNode && !bytes.Contains(data, typ) && !(blocks && bytes.Contains(data, blockTyp)) {
			continue
		}
		if sum := sha256.Sum256(data); string(sum[:]) != string(cid[len(cidHead):]) {
			return nil, errForm
		}
		switch {
		case isCommit:
			if err := p.keep(len(data)); err != nil {
				return nil, err
			}
			p.commit = bytes.Clone(data)
		case isNode:
			if err := p.keepNode(link(cid), data); err != nil {
				return nil, err
			}
		default:
			did, kind, ok := recordOf(data)
			if !ok || kind == blockCollection && !blocks {
				continue
			}
			if err := p.keep(len(did) + blockCost); err != nil {
				return nil, err
			}
			if kind == blockCollection {
				p.blocked[link(cid)] = did
			} else {
				p.follows[link(cid)] = did
			}
		}
	}
}

// rootOf gives the CID of the commit in the head of the file.
func rootOf(head []byte) (link, error) {
	m := [...]cborMember{{name: "roots"}, {name: "version"}}
	if cborMembers(head, m[:]) != nil || m[0].value == nil || m[1].value == nil {
		return "", errForm
	}
	major, n, list, err := cborStart(m[0].value)
	if v, ok := cborNumber(m[1].value); !ok || v != 1 || err != nil || major != cborList || n == 0 {
		return "", errForm
	}
	first, _, err := cborNext(list, 1)
	root, ok := cborLink(first)
	if err != nil || !ok {
		return "", errForm
	}
	return link(root), nil
}

// recordOf gives the account of a follow record or of a block record, and its
// collection. The account is "" when it has no valid form. It reports false for
// another record: a post may hold the name of the collection in a member.
func recordOf(data []byte) (did, collection string, ok bool) {
	m := [...]cborMember{{name: "$type"}, {name: "subject"}}
	if cborMembers(data, m[:]) != nil {
		return "", "", false
	}
	typ, ok := cborString(m[0].value, cborText)
	if collection = string(typ); !ok || collection != followCollection && collection != blockCollection {
		return "", "", false
	}
	subject, ok := cborString(m[1].value, cborText)
	if !ok || !didRE.Match(subject) {
		return "", collection, true
	}
	return string(subject), collection, true
}

// name gives the CID in the form that atproto uses in a text.
func (l link) name() string {
	return "b" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(l)))
}

// maxTreeKey is the most bytes of a key of the tree. A collection has at most
// 317 and a record key 512.
const maxTreeKey = 1024

// eachEntry reads a node. It calls first with the link of the node before the
// first entry, and then entry with each entry: its whole key, its record and
// the link of the node after it. A link of no node is nil. The bytes are valid
// in the call alone.
func eachEntry(node []byte, first func(before []byte) error, entry func(key, record, after []byte) error) error {
	m := [...]cborMember{{name: "e"}, {name: "l"}}
	if cborMembers(node, m[:]) != nil {
		return errForm
	}
	before, ok := linkOrNone(m[1].value)
	major, n, rest, err := cborStart(m[0].value)
	if !ok || err != nil || major != cborList {
		return errForm
	}
	if err := first(before); err != nil {
		return err
	}
	key := make([]byte, 0, maxTreeKey)
	for range n {
		var e []byte
		if e, rest, err = cborNext(rest, 1); err != nil {
			return errForm
		}
		m := [...]cborMember{{name: "p"}, {name: "k"}, {name: "v"}, {name: "t"}}
		if cborMembers(e, m[:]) != nil {
			return errForm
		}
		p, ok1 := cborNumber(m[0].value)
		k, ok2 := cborString(m[1].value, cborBytes)
		record, ok3 := cborLink(m[2].value)
		after, ok4 := linkOrNone(m[3].value)
		if !ok1 || !ok2 || !ok3 || !ok4 || p > uint64(len(key)) || int(p)+len(k) > maxTreeKey {
			return errForm
		}
		key = append(key[:p], k...)
		if err := entry(key, record, after); err != nil {
			return err
		}
	}
	return nil
}

// linkOrNone gives the link of a member, or nil for null and for no member.
func linkOrNone(value []byte) ([]byte, bool) {
	if value == nil || string(value) == cborNull {
		return nil, true
	}
	return cborLink(value)
}

// below is a node below another one. Each key below it is above lo and below
// hi, and an hi of "" is no bound.
type below struct {
	at     link
	lo, hi string
}

// followNodes walks the tree from root and gives the line of each node that the
// repository holds and that can hold a follow. whole says that each one must be
// there, with each record.
func (p *followRepo) followNodes(root link, whole bool) ([]json.RawMessage, error) {
	var out []json.RawMessage
	seen := map[link]bool{}
	var walk func(n below, depth int) error
	walk = func(n below, depth int) error {
		// A tree holds no node twice.
		if seen[n.at] || depth > maxTreeDepth {
			return errForm
		}
		if err := p.keep(blockCost); err != nil {
			return err
		}
		seen[n.at] = true
		data, ok := p.nodes[n.at]
		if _, bare := p.bare[[sha256.Size]byte([]byte(n.at[len(cidHead):]))]; bare {
			data, ok = []byte(bareNode), true
		}
		if !ok && whole {
			return errForm
		} else if !ok {
			return nil
		}
		line, todo, err := p.followNode(n, data, whole)
		if err != nil {
			return err
		}
		if err := p.keep(len(line)); err != nil {
			return err
		}
		out = append(out, line)
		for _, b := range todo {
			if err := walk(b, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(below{at: root}, 0); err != nil {
		return nil, err
	}
	return out, nil
}

// followNode gives the line of one node, and the nodes below it that can hold
// a follow.
func (p *followRepo) followNode(at below, data []byte, whole bool) (json.RawMessage, []below, error) {
	n := followNode{Node: at.at.name(), Entries: []followEntry{}}
	var todo []below
	long := 0
	add := func(e followEntry) error {
		// The names of the members and a DID have fewer than 300 bytes.
		if long += len(e.Key) + len(e.Record) + len(e.Node) + 300; long > maxNodeLine {
			return errSize
		}
		n.Entries = append(n.Entries, e)
		return nil
	}
	// open is the node after the last entry: its hi is the next key.
	open := below{lo: at.lo}
	last := []byte(at.lo)
	end := func(hi string) error {
		if open.at == "" || !p.wantsRange(open.lo, hi) {
			return nil
		}
		open.hi = hi
		if err := p.keep(len(open.lo) + blockCost); err != nil {
			return err
		}
		todo = append(todo, open)
		return add(followEntry{Node: open.at.name()})
	}
	err := eachEntry(data, func(before []byte) error {
		open.at = link(before)
		return nil
	}, func(key, record, after []byte) error {
		if string(key) <= string(last) || at.hi != "" && string(key) >= at.hi {
			return errForm
		}
		last = append(last[:0], key...)
		if open.at != "" {
			if err := end(string(key)); err != nil {
				return err
			}
		}
		if open = (below{at: link(after)}); open.at != "" {
			open.lo = string(key)
		}
		records, block := p.follows, false
		name, ok := bytes.CutPrefix(key, []byte(followStart))
		if !ok && p.blocks {
			name, ok = bytes.CutPrefix(key, []byte(blockStart))
			records, block = p.blocked, true
		}
		if !ok || !keyOfRecord.Match(name) {
			return nil
		}
		e := followEntry{Key: string(name), Record: link(record).name(), Block: block}
		if did, ok := records[link(record)]; ok {
			e.DID = &did
		} else if whole {
			return errForm
		}
		return add(e)
	})
	if err == nil {
		err = end(at.hi)
	}
	if err != nil {
		return nil, nil, err
	}
	line, err := json.Marshal(n)
	if err != nil {
		return nil, nil, err
	}
	return line, todo, nil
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
	m := [...]cborMember{{name: "did"}, {name: "rev"}, {name: "data"}}
	if cborMembers(p.commit, m[:]) != nil {
		return nil, end, errForm
	}
	who, ok1 := cborString(m[0].value, cborText)
	rev, ok2 := cborString(m[1].value, cborText)
	root, ok3 := cborLink(m[2].value)
	if !ok1 || !ok2 || !ok3 || string(who) != did || !keyForm.Match(rev) {
		return nil, end, errForm
	}
	nodes, err := p.followNodes(link(root), whole)
	end.Rev, end.Root = string(rev), link(root).name()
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
		stateStatus(ctx, http.StatusOK)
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
	stateStatus(ctx, resp.StatusCode)
	p, err := readRepo(&counted{resp.Body, maxRepo}, in.Blocks)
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
