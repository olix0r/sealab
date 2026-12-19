package bsky

import (
	"log/slog"

	"sealab/internal/service"
)

// AccountProtocol is what the account service speaks: the endpoints Account,
// Notifications, Like, Reply and Labeler, with the bodies, answers and errors that
// their descriptions state.
const AccountProtocol = "sealab.olix0r.net/bluesky/account/v1"

// AccountConfig is the configuration of an account service.
type AccountConfig struct {
	// Name is the service's name, such as bsky.account.
	Name string
	// Network is the network of the account. The zero value is Bluesky.
	Network Network
	// Session is the account's session. Account and Notifications answer
	// unavailable when it is nil, and Like, Reply and Labeler need it.
	Session *Session
	// Log receives one line for each call of Like, Reply or Labeler that reaches an
	// endpoint.
	Log *slog.Logger
	// MaxLikesPerHour and MaxRepliesPerHour bound the calls of Like and of
	// Reply in an hour. A bound of 0 refuses each call.
	MaxLikesPerHour   int
	MaxRepliesPerHour int
	// MaxLabelerPerHour bounds the calls of Labeler in an hour, as the other
	// bounds do.
	MaxLabelerPerHour int
}

// NewAccount returns the account service.
func NewAccount(c AccountConfig) service.Service {
	s, _ := newAccount(c)
	return s
}

func newAccount(c AccountConfig) (service.Service, *actor) {
	c.Network = c.Network.orBluesky()
	a := &actor{c: c}
	labeler := ""
	if c.Network.full {
		labeler = " Labeler sets the policies of the labeler record of the account and keeps the record's other members."
	}
	return service.Service{
		Name:        c.Name,
		Protocol:    c.Network.accountProtocol,
		Description: "Reads and acts for one account of " + c.Network.name + ", which the service signs in to, once, with an app password that the caller never sees. Account gives the account's did and handle, and Notifications reads its notifications, and the answer of Notifications is the output of the server's query, unchanged. Like and Reply make likes and replies: the service builds each record itself, a caller names a post and, for a reply, gives the text, and no other member of a call reaches the record. A caller may give a key, which makes a retry safe: Like and Reply give unknown when the record may exist, and the same key then gives the record that the first try made." + labeler + " Each act has its own bound in an hour. The service states the status of the server's answer, and the cause of an unavailable or an unknown, in the trailer Sealab-Facts for the Linker.",
		Endpoints:   append(readEndpoints(c.Session, c.Network), a.endpoints()...),
	}, a
}
