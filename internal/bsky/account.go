package bsky

import (
	"log/slog"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// AccountProtocol is what the account service speaks: the endpoints Account,
// Notifications, WaitNotifications, Feed, Like, Reply, Post, Follow, Unfollow, Labeler
// and StarterPack, with the bodies, answers and errors that their descriptions
// state.
const AccountProtocol = "sealab.olix0r.net/bluesky/account/v1"

// AccountConfig is the configuration of an account service.
type AccountConfig struct {
	// Name is the service's name, such as bsky.account.
	Name string
	// Network is the network of the account. The zero value is Bluesky.
	Network Network
	// Session is the account's session. Account, Notifications,
	// WaitNotifications and Feed answer unavailable when it is nil, and Like,
	// Reply, Post, Follow, Unfollow, Labeler and StarterPack need it.
	Session *Session
	// Log receives one line for each call of Like, Reply, Post, Follow, Unfollow,
	// Labeler or StarterPack that reaches an endpoint.
	Log *slog.Logger
	// MaxLikesPerHour and MaxRepliesPerHour bound the calls of Like and of
	// Reply in an hour. A bound of 0 refuses each call.
	MaxLikesPerHour   int
	MaxRepliesPerHour int
	// MaxPostsPerHour bounds the calls of Post in an hour, as the other bounds
	// do. So the zero value makes a service that starts no thread.
	MaxPostsPerHour int
	// MaxFollowsPerHour bounds the calls of Follow in an hour, as the other
	// bounds do. So the zero value makes a service that follows nobody.
	MaxFollowsPerHour int
	// MaxUnfollowsPerHour bounds the calls of Unfollow in an hour, as the other
	// bounds do. So the zero value makes a service that takes back no follow.
	MaxUnfollowsPerHour int
	// MaxLabelerPerHour bounds the calls of Labeler in an hour, as the other
	// bounds do.
	MaxLabelerPerHour int
	// MaxPackRecordsPerHour bounds the records that StarterPack writes in an
	// hour, and not its calls: one call can write hundreds. So the zero value
	// makes a service that keeps no starter pack.
	MaxPackRecordsPerHour int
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
		labeler = " Labeler sets the policies of the labeler record of the account and keeps the record's other members. StarterPack makes a starter pack of the account hold the name, the description and the members that the caller gives."
	}
	return service.Service{
		Name:        c.Name,
		Protocol:    c.Network.accountProtocol,
		Description: "Reads and acts for one account of " + c.Network.name + ", which the service signs in to, once, with an app password that the caller never sees. Account gives the account's did and handle, Notifications reads its notifications, WaitNotifications holds a call until they change, and Feed reads a feed as the account; the answers of Notifications and Feed are the output of the server's query, unchanged. Like, Reply and Post make likes, replies and posts that start a thread: the service builds each record itself, a caller names a post for a like or a reply, gives the text of a reply or a post, and no other member of a call reaches the record. Follow follows an account and Unfollow deletes each follow of one. A caller may give a key, which makes a retry safe: Like, Reply, Post and Follow give unknown when the record may exist, and the same key then gives the record that the first try made." + labeler + " Each act has its own bound in an hour. The service states the status of the server's answer, and the cause of an unavailable or an unknown, in the trailer Sealab-Facts for the Linker.",
		Endpoints:   append(readEndpoints(c.Session, c.Network), a.endpoints()...),
	}, a
}
