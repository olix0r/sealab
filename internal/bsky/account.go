package bsky

import (
	"log/slog"

	"sealab/internal/service"
)

// AccountProtocol is what the account service speaks: the endpoints Account,
// Notifications, Like and Reply, with the bodies, answers and errors that
// their descriptions state.
const AccountProtocol = "sealab.olix0r.net/bluesky/account/v1"

// AccountConfig is the configuration of an account service.
type AccountConfig struct {
	// Name is the service's name, such as bsky.account.
	Name string
	// Session is the account's session. Account and Notifications answer
	// unavailable when it is nil, and Like and Reply need it.
	Session *Session
	// Log receives one line for each call of Like or Reply that reaches an
	// endpoint.
	Log *slog.Logger
	// MaxLikesPerHour and MaxRepliesPerHour bound the calls of Like and of
	// Reply in an hour. A bound of 0 refuses each call.
	MaxLikesPerHour   int
	MaxRepliesPerHour int
}

// NewAccount returns the account service.
func NewAccount(c AccountConfig) service.Service {
	s, _ := newAccount(c)
	return s
}

func newAccount(c AccountConfig) (service.Service, *actor) {
	a := &actor{c: c}
	return service.Service{
		Name:        c.Name,
		Protocol:    AccountProtocol,
		Description: "Reads and acts for one Bluesky account, which the service signs in to, once, with an app password that the caller never sees. Account gives the account's did and handle, and Notifications reads its notifications, and the answer of Notifications is the output of the server's query, unchanged. Like and Reply make likes and replies: the service builds each record itself, a caller names a post and, for a reply, gives the text, and no other member of a call reaches the record. Each act has its own bound in an hour. The service states the status of the server's answer, and the cause of an unavailable, in the trailer Sealab-Facts for the Linker.",
		Endpoints:   append(readEndpoints(c.Session), a.endpoints()...),
	}, a
}
