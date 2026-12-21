package bsky

import "regexp"

// Network is one network of the AT Protocol that the service can serve. It is
// Bluesky or Delve, and the zero value is Bluesky. The two have the same
// queries and the same members, below another prefix of their lexicons.
type Network struct {
	// name is the network's name in a text.
	name string
	// lexicon is the prefix of the network's collections and queries.
	lexicon string
	// image is the rendition of an image that the endpoint Image asks for.
	image string
	// proxy is the value of the header atproto-proxy of a query that the
	// account's server passes on, or "" for none.
	proxy string
	// postURI is the form of a post that a call may name.
	postURI *regexp.Regexp
	// The protocols of the two modes.
	readProtocol, accountProtocol string
	// origin and imageOrigin are the defaults of the mode read.
	origin, imageOrigin string
	// full is true for a network that has the endpoints Changes, Labeler and
	// StarterPack.
	full bool
}

// Bluesky is the network of the lexicons app.bsky.
var Bluesky = Network{
	name:            "Bluesky",
	lexicon:         "app.bsky.",
	image:           "feed_thumbnail",
	postURI:         postForm("app.bsky.feed.post"),
	readProtocol:    ReadProtocol,
	accountProtocol: AccountProtocol,
	origin:          DefaultOrigin,
	imageOrigin:     DefaultImageOrigin,
	full:            true,
}

// Delve is Delvetown, the network of the lexicons town.delve. Its AppView
// serves the images too.
//
// On its image host feed_fullsize is the smaller rendition, with a longer side
// of 1000 pixels and about 300 KB. Its feed_thumbnail has 2000 pixels, and as
// JPEG it is often above the bound of an answer.
//
// An account of Delvetown may be on any server, and that server knows no query
// of Delvetown: the header names the AppView that the server asks. A host of
// Bluesky passes such a query on for a session of an app password, and
// bsky.social, which stands before those hosts, does not.
var Delve = Network{
	name:            "Delvetown",
	lexicon:         "town.delve.",
	image:           "feed_fullsize",
	proxy:           "did:web:api.delve.town#bsky_appview",
	postURI:         postForm("town.delve.feed.post"),
	readProtocol:    DelveReadProtocol,
	accountProtocol: DelveAccountProtocol,
	origin:          "https://api.delve.town",
	imageOrigin:     "https://api.delve.town",
}

// The protocols of a service for Delvetown. They are not those of Bluesky,
// because the uris and the records of the two networks differ, and a service
// of one refuses a post of the other.
const (
	DelveReadProtocol    = "sealab.olix0r.net/delve/read/v1"
	DelveAccountProtocol = "sealab.olix0r.net/delve/account/v1"
)

// NetworkOf returns the network of a name that the flag --network takes.
func NetworkOf(name string) (Network, bool) {
	switch name {
	case "bluesky":
		return Bluesky, true
	case "delve":
		return Delve, true
	}
	return Network{}, false
}

// Origins returns the default origins of the mode read: the AppView and the
// image host.
func (n Network) Origins() (appView, image string) { return n.origin, n.imageOrigin }

// Full reports whether the network has the endpoints Changes, Labeler and
// StarterPack.
func (n Network) Full() bool { return n.full }

// id returns the name of a collection or a query of the network, such as
// app.bsky.feed.post for feed.post.
func (n Network) id(s string) string { return n.lexicon + s }

// orBluesky returns Bluesky for the zero value.
func (n Network) orBluesky() Network {
	if n.lexicon == "" {
		return Bluesky
	}
	return n
}

// postForm returns the one form of a post that a call may name. This is a
// belief that nobody checked against a real server: a did:plc identifier is 24
// characters of base32 in lower case, and the lexicon of the post gives each
// record a key of the form tid, which is 13 such characters.
func postForm(collection string) *regexp.Regexp {
	return regexp.MustCompile(`^at://` + didForm + `/` + regexp.QuoteMeta(collection) + `/` + tidForm + `$`)
}
