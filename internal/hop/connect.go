package hop

import "context"

type speakerKey struct{}

// WithSpeaker returns ctx with the speaker that the CONNECT of the call's
// connection states (sealab.olix0r.net/connect/v1): system is true when the
// Linker sends its own export. A server of that protocol puts it in the
// context of each call of the connection.
func WithSpeaker(ctx context.Context, system bool) context.Context {
	return context.WithValue(ctx, speakerKey{}, system)
}

// Speaker returns the speaker of WithSpeaker. stated is false for a context
// that has none.
func Speaker(ctx context.Context) (system, stated bool) {
	system, stated = ctx.Value(speakerKey{}).(bool)
	return system, stated
}
