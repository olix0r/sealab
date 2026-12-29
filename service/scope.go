package service

import (
	"context"
	"fmt"
	"strings"
)

// ScopeHeader carries the realm path of the caller on the hop from the Linker
// to a service. docs/realm-contract.md, "The caller and its scope", fixes it.
// A server of connect/v1 sets it itself, from CONNECT, in place of what the
// client wrote.
const ScopeHeader = "Sealab-Realm"

// SpeakerHeader says, on the hop from the Linker to the telemetry service,
// that the Linker itself states the export: its value is SpeakerSystem. The
// path in ScopeHeader is then the path that the export is about, and not a
// caller's.
//
// The Linker removes the header from every call that it forwards, so no
// caller of a realm's socket or of the host's can state it. A server of
// connect/v1 removes it from each request, and sets it from CONNECT alone. A
// service that reads it trusts the Linker for that, as it does for ScopeHeader.
const SpeakerHeader = "Sealab-Speaker"

// SpeakerSystem is the one value of SpeakerHeader.
const SpeakerSystem = "system"

// MaxIDLength is the longest realm id that docs/realm-contract.md, "Names",
// allows.
const MaxIDLength = 32

// RealmPath names a realm by the ids from the root down to it, as
// docs/realm-contract.md, "Names", defines it: "/" is the root, and "/a/b" is
// the realm b below the realm a. A path has one spelling, so two paths are
// equal exactly when their values are equal.
//
// The zero RealmPath is no path. It is not the root: a caller that is not
// known must never read as the root.
type RealmPath struct {
	// p is the spelling: "/" or one or more "/<id>". It is "" for the zero
	// value.
	p string
}

// RootPath returns the path of the root realm.
func RootPath() RealmPath { return RealmPath{"/"} }

// ParseRealmPath reads a path in its one spelling. It reports an invalid
// argument for any other text.
func ParseRealmPath(s string) (RealmPath, error) {
	if s == "/" {
		return RootPath(), nil
	}
	rest, ok := strings.CutPrefix(s, "/")
	if !ok {
		return RealmPath{}, Errorf(InvalidArgument, "%q is not a realm path: a path is / or one or more /<id>", s)
	}
	for id := range strings.SplitSeq(rest, "/") {
		if !ValidID(id) {
			return RealmPath{}, Errorf(InvalidArgument, "%q is not a realm path: an id is 1 to %d lower-case letters and digits", s, MaxIDLength)
		}
	}
	return RealmPath{s}, nil
}

// ValidID reports whether s is a realm id: 1 to 32 characters of [a-z0-9].
func ValidID(s string) bool {
	if len(s) == 0 || len(s) > MaxIDLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// String returns the spelling of p, or "" for the zero path.
func (p RealmPath) String() string { return p.p }

// IsZero reports whether p is the zero path, which names no realm.
func (p RealmPath) IsZero() bool { return p.p == "" }

// IsRoot reports whether p is the path of the root realm.
func (p RealmPath) IsRoot() bool { return p.p == "/" }

// Parts returns the ids of p from the top down. The root has none.
func (p RealmPath) Parts() []string {
	if p.p == "" || p.p == "/" {
		return nil
	}
	return strings.Split(p.p[1:], "/")
}

// Depth returns the number of ids in p. The root's depth is 0.
func (p RealmPath) Depth() int { return len(p.Parts()) }

// Last returns the id of the realm that p names, or "" for the root.
func (p RealmPath) Last() string {
	if p.p == "" || p.p == "/" {
		return ""
	}
	return p.p[strings.LastIndexByte(p.p, '/')+1:]
}

// Parent returns the path of the realm above p. It reports false for the root
// and for the zero path.
func (p RealmPath) Parent() (RealmPath, bool) {
	if p.p == "" || p.p == "/" {
		return RealmPath{}, false
	}
	i := strings.LastIndexByte(p.p, '/')
	if i == 0 {
		return RootPath(), true
	}
	return RealmPath{p.p[:i]}, true
}

// Child returns the path of the realm id below p.
func (p RealmPath) Child(id string) (RealmPath, error) {
	switch {
	case p.p == "":
		return RealmPath{}, Errorf(Internal, "the zero path has no child")
	case !ValidID(id):
		return RealmPath{}, Errorf(InvalidArgument, "%q is not a realm id: use 1 to %d lower-case letters and digits", id, MaxIDLength)
	case p.p == "/":
		return RealmPath{"/" + id}, nil
	}
	return RealmPath{p.p + "/" + id}, nil
}

// Contains reports whether q is p or a realm below p. It compares the ids one
// by one: /ab does not contain /abc. The zero path contains nothing and is
// contained by nothing.
func (p RealmPath) Contains(q RealmPath) bool {
	if p.p == "" || q.p == "" {
		return false
	}
	outer, inner := p.Parts(), q.Parts()
	if len(inner) < len(outer) {
		return false
	}
	for i, id := range outer {
		if inner[i] != id {
			return false
		}
	}
	return true
}

// From returns p as a realm at q may learn it: the ids of p below the lowest
// realm that holds both, or "/" when p is that realm. The path names nothing
// of that realm or above it. It is the zero path when p or q is.
func (p RealmPath) From(q RealmPath) RealmPath {
	if p.IsZero() || q.IsZero() {
		return RealmPath{}
	}
	ids, other := p.Parts(), q.Parts()
	for len(ids) > 0 && len(other) > 0 && ids[0] == other[0] {
		ids, other = ids[1:], other[1:]
	}
	return RealmPath{"/" + strings.Join(ids, "/")}
}

type scopeKey struct{}

// Scope returns the scope of the call that ctx belongs to: the realm path of
// the caller. Handler puts it in the context of each call, from the request's
// ScopeHeader.
//
// This function is the only place in the repository where a service learns
// its caller. No endpoint takes the caller's realm as input, and no endpoint
// reads the header itself (docs/realm-contract.md, "The caller and its scope").
// The header is only how the scope reaches a service: when a socket of the
// service is bound to a scope instead, only this function and Handler change,
// and no endpoint does.
//
// Scope reports an internal error for a context that no call of Handler made.
func Scope(ctx context.Context) (RealmPath, error) {
	p, ok := ctx.Value(scopeKey{}).(RealmPath)
	if !ok || p.IsZero() {
		return RealmPath{}, Errorf(Internal, "the call has no scope")
	}
	return p, nil
}

// withScope returns ctx with the scope p.
func withScope(ctx context.Context, p RealmPath) context.Context {
	return context.WithValue(ctx, scopeKey{}, p)
}

// scopeOf reads the scope of a request from its header values. Exactly one
// value is allowed, and a missing header never means the root.
func scopeOf(values []string) (RealmPath, error) {
	switch len(values) {
	case 0:
		return RealmPath{}, Errorf(InvalidArgument, "the request has no %s header", ScopeHeader)
	case 1:
	default:
		return RealmPath{}, Errorf(InvalidArgument, "the request has %d %s headers, want one", len(values), ScopeHeader)
	}
	p, err := ParseRealmPath(values[0])
	if err != nil {
		return RealmPath{}, Errorf(InvalidArgument, "the %s header is not a realm path: a path is / or one or more /<id>", ScopeHeader)
	}
	return p, nil
}

// GoString keeps a path readable in test output.
func (p RealmPath) GoString() string { return fmt.Sprintf("RealmPath(%q)", p.p) }
