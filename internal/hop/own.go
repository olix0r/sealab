package hop

import (
	"context"
	"net/http"
	"strings"
)

// ownPrefix starts the name of each header of sealab's own. Such a header
// speaks between a caller, the Linker and a service, and never to a provider.
const ownPrefix = "Sealab-"

// RemoveOwn removes from h each header whose name starts with "Sealab-", in
// any case of letters, and returns the headers that it removed, by their
// canonical names.
func RemoveOwn(h http.Header) http.Header {
	removed := http.Header{}
	for name, values := range h {
		if len(name) >= len(ownPrefix) && strings.EqualFold(name[:len(ownPrefix)], ownPrefix) {
			key := http.CanonicalHeaderKey(name)
			removed[key] = append(removed[key], values...)
			delete(h, name)
		}
	}
	return removed
}

type ownKey struct{}

// WithOwn returns ctx with the headers that RemoveOwn took from a request. A
// handler of package service gets no such header on its request, so that a
// handler that copies the headers onward passes none; the handlers of sealab's
// own that read one take it from here.
func WithOwn(ctx context.Context, removed http.Header) context.Context {
	return context.WithValue(ctx, ownKey{}, removed)
}

// Own returns the headers of WithOwn, and nil for a context without them.
func Own(ctx context.Context) http.Header {
	h, _ := ctx.Value(ownKey{}).(http.Header)
	return h
}
