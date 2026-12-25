package service

import "context"

type restKey struct{}

// Rest returns what follows the endpoint in the path of the call that ctx is
// the context of, for an endpoint that takes a rest: for a POST of /<service>/<endpoint>/a/b it is "a/b". It is
// "" for a POST of the endpoint's own path, and outside a call. It is byte for
// byte as the request has it, escapes and all, and no part of it is empty, "."
// or "..".
func Rest(ctx context.Context) string {
	rest, _ := ctx.Value(restKey{}).(string)
	return rest
}
