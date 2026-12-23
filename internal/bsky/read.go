// Package bsky is the Bluesky service, which serves one network, Bluesky or
// Delvetown (Network). The mode read reads public data from
// one AppView, and the image of a post from one image host, with no account
// and no secret.
// The mode account serves one account through a Session: it reads the
// account's notifications, makes likes and replies, and sets the policies of
// a labeler.
// docs/reference/bluesky.md, "The Bluesky service", says what each mode does.
package bsky

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// DefaultOrigin is the public AppView.
const DefaultOrigin = "https://public.api.bsky.app"

// DefaultImageOrigin is the public host of the images of posts.
const DefaultImageOrigin = "https://cdn.bsky.app"

// callTimeout ends a call to the AppView or to the image host.
const callTimeout = 30 * time.Second

// maxAnswer is the most bytes of an answer that the service passes on. It
// reads one byte more, to tell an answer of this size from a longer one.
const maxAnswer = 1 << 20

// The bounds of the parameters, and the default of parentHeight. The default
// of depth is 0.
const (
	maxDepth            = 32
	maxParentHeight     = 32
	defaultParentHeight = 8
	maxLimit            = 100
	maxQuery            = 300
	maxActors           = 25
	maxPosts            = 25
)

// ReadProtocol is what the read service speaks: the endpoints Thread, Profile,
// Follows, Followers, AuthorFeed, Posts, Image, Search, Profiles, Changes, SigningKey, Caller and FollowRecords, with the bodies, answers and
// errors that their descriptions state.
const ReadProtocol = "sealab.olix0r.net/bluesky/read/v1"

// Config is the configuration of a read service.
type Config struct {
	// Name is the service's name, such as bsky.read.
	Name string
	// Network is the network to read. The zero value is Bluesky.
	Network Network
	// Origin is the AppView's address, from ParseOrigin.
	Origin *url.URL
	// ImageOrigin is the image host's address, from ParseOrigin.
	ImageOrigin *url.URL
	// StreamOrigin is Jetstream's address, from ParseStreamOrigin. Only
	// Bluesky has one.
	StreamOrigin *url.URL
	// DirectoryOrigin is the address of the directory of accounts, from
	// ParseOrigin. Only Bluesky has one.
	DirectoryOrigin *url.URL
	// directoryTimeout bounds one request to the directory, and a test
	// shortens it. 0 means defaultDirectoryTimeout.
	directoryTimeout time.Duration
	// Log receives the line that says that a wait begins. Nil means no log.
	Log *slog.Logger
	// Clock gives the time of a wait. Nil means time.Now; a test moves it.
	Clock func() time.Time
	// hosts makes the requests to the servers of accounts, and a test sets it.
	// Nil means the client that connects to public addresses alone.
	hosts *http.Client
	// timing holds the periods of a stream, and a test shortens them. The
	// zero value gives defaultTiming.
	timing timing
}

// ParseOrigin reads the address of the AppView or of the image host. It takes http for a stand-in.
func ParseOrigin(s string) (*url.URL, error) {
	return parseOrigin(s, "http", "https")
}

// parseOrigin reads an origin whose scheme is one of schemes.
func parseOrigin(s string, schemes ...string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || !slices.Contains(schemes, u.Scheme) || u.Host == "" || u.Hostname() == "" ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("the address %q is not a scheme, %s, and a host with perhaps a port, without a path", s, strings.Join(schemes, " or "))
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

type threadInput struct {
	URI          string `json:"uri" jsonschema:"The at:// URI of the post, of the form at://DID/COLLECTION/TID, where COLLECTION is the network's collection of posts."`
	ParentHeight *int   `json:"parentHeight,omitempty" jsonschema:"How many levels of parents to include, from 0 to 32. Absent: 8."`
	Depth        *int   `json:"depth,omitempty" jsonschema:"How many levels of replies to include, from 0 to 32. Absent: 0, which is no reply."`
}

type imageInput struct {
	DID string `json:"did" jsonschema:"The DID of the account that holds the image, in the form did:plc:IDENTIFIER, where IDENTIFIER is 24 characters of base32 in lower case, or did:web:HOST."`
	CID string `json:"cid" jsonschema:"The CID of the image, as an embed of a post gives it: the prefix b, then 7 to 255 characters of base32 in lower case."`
}

type imageAnswer struct {
	Mime string `json:"mime" jsonschema:"The media type of the image, without parameters, such as image/jpeg."`
	Data string `json:"data" jsonschema:"The image, in base64 (standard alphabet, with padding)."`
}

type searchInput struct {
	Q      string `json:"q" jsonschema:"The text to search for in the handles and the names of accounts, from 1 to 300 bytes."`
	Limit  *int   `json:"limit,omitempty" jsonschema:"How many accounts to return at most, from 1 to 100. Absent: the AppView's own default."`
	Cursor string `json:"cursor,omitempty" jsonschema:"The cursor of an earlier answer, to read the next page. Absent: the first page."`
}

type postsInput struct {
	URIs []string `json:"uris" jsonschema:"The at:// URIs of the posts, each of the form at://DID/COLLECTION/TID, where COLLECTION is the collection of posts that the endpoint names: from 1 to 25."`
}

type profilesInput struct {
	Actors []string `json:"actors" jsonschema:"The accounts, each its handle, such as bsky.app, or its DID: from 1 to 25."`
}

type profileInput struct {
	Actor string `json:"actor" jsonschema:"The account: its handle, such as bsky.app, or its DID."`
}

type followsInput struct {
	Actor  string `json:"actor" jsonschema:"The account: its handle, such as bsky.app, or its DID."`
	Limit  *int   `json:"limit,omitempty" jsonschema:"How many follows to return at most, from 1 to 100. Absent: the AppView's own default."`
	Cursor string `json:"cursor,omitempty" jsonschema:"The cursor of an earlier answer, to read the next page. Absent: the first page."`
}

type authorFeedInput struct {
	Actor  string `json:"actor" jsonschema:"The account: its handle, such as bsky.app, or its DID."`
	Limit  *int   `json:"limit,omitempty" jsonschema:"How many entries of the feed to return at most, from 1 to 100. Absent: the AppView's own default."`
	Cursor string `json:"cursor,omitempty" jsonschema:"The cursor of an earlier answer, to read the next page. Absent: the first page."`
	Filter string `json:"filter,omitempty" jsonschema:"Which entries to return: one of posts_with_replies, posts_no_replies, posts_with_media, posts_and_author_threads, posts_with_video. Absent: the AppView's own default."`
}

type feedInput struct {
	Feed   string `json:"feed" jsonschema:"The at:// URI of the feed, of the form at://DID/COLLECTION/KEY, where COLLECTION is the network's collection of feed generators."`
	Limit  *int   `json:"limit,omitempty" jsonschema:"How many entries of the feed to return at most, from 1 to 100. Absent: the AppView's own default."`
	Cursor string `json:"cursor,omitempty" jsonschema:"The cursor of an earlier answer, to read the next page. Absent: the first page."`
}

// feedQuery is the query of the endpoint Feed of both modes, below the prefix
// of the network.
const feedQuery = "feed.getFeed"

// query returns the parameters of the query, or an error for a limit out of
// its range.
func (in feedInput) query() (url.Values, error) {
	q := url.Values{"feed": {in.Feed}}
	if in.Limit != nil {
		if *in.Limit < 1 || *in.Limit > maxLimit {
			return nil, service.Errorf(service.InvalidArgument, "limit is %d, and it must be from 1 to %d", *in.Limit, maxLimit)
		}
		q.Set("limit", strconv.Itoa(*in.Limit))
	}
	if in.Cursor != "" {
		q.Set("cursor", in.Cursor)
	}
	return q, nil
}

// authorFeedFilters are the values of the parameter filter that the query
// getAuthorFeed names.
var authorFeedFilters = []string{"posts_with_replies", "posts_no_replies", "posts_with_media", "posts_and_author_threads", "posts_with_video"}

// The forms of the members of imageInput. These are beliefs that nobody
// checked against a real server: atproto's specification, "Data Model", gives
// the CID of a blob as CIDv1 in base32 with the multibase prefix b, and
// atproto's syntax for a CID bounds it at 256 characters. A CID of a real
// image has 59 characters and starts with bafkrei.
var (
	didRE = regexp.MustCompile(`^` + didForm + `$`)
	cidRE = regexp.MustCompile(`^b[a-z2-7]{7,255}$`)
)

// answer holds the AppView's answer, which the service passes on as it is.
type answer struct{ raw json.RawMessage }

func (a answer) MarshalJSON() ([]byte, error) { return a.raw, nil }

// The output types are one for each query, so that each schema names its
// query. They promote MarshalJSON from answer.
type (
	threadAnswer     struct{ answer }
	profileAnswer    struct{ answer }
	followsAnswer    struct{ answer }
	followersAnswer  struct{ answer }
	authorFeedAnswer struct{ answer }
	feedAnswer       struct{ answer }
	postsAnswer      struct{ answer }
	searchAnswer     struct{ answer }
	profilesAnswer   struct{ answer }
)

// outputSchema describes the output of a query, named without the prefix of
// the network's lexicons: a type has one schema for every network.
func outputSchema(query string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Description: "The output of the query that the endpoint names, " + query + " below the prefix of the network's lexicons, unchanged: one JSON object with the members that the query defines."}
}

func (threadAnswer) JSONSchema() *jsonschema.Schema {
	return outputSchema("feed.getPostThread")
}
func (profileAnswer) JSONSchema() *jsonschema.Schema {
	return outputSchema("actor.getProfile")
}
func (followsAnswer) JSONSchema() *jsonschema.Schema {
	return outputSchema("graph.getFollows")
}

func (followersAnswer) JSONSchema() *jsonschema.Schema {
	return outputSchema("graph.getFollowers")
}

func (authorFeedAnswer) JSONSchema() *jsonschema.Schema {
	return outputSchema("feed.getAuthorFeed")
}

func (feedAnswer) JSONSchema() *jsonschema.Schema {
	return outputSchema(feedQuery)
}

func (postsAnswer) JSONSchema() *jsonschema.Schema {
	return outputSchema("feed.getPosts")
}

func (searchAnswer) JSONSchema() *jsonschema.Schema {
	return outputSchema("actor.searchActors")
}
func (profilesAnswer) JSONSchema() *jsonschema.Schema {
	return outputSchema("actor.getProfiles")
}

// reader is a read service.
type reader struct {
	name   string
	net    Network
	origin *url.URL
	// imageOrigin is the image host.
	imageOrigin *url.URL
	client      *http.Client
	// streamOrigin is Jetstream. dialer makes its connections.
	streamOrigin *url.URL
	dialer       *http.Client
	timing       timing
	streams      streamBounds
	log          *slog.Logger
	clock        func() time.Time
	// directoryOrigin is the directory of accounts. directory makes the
	// requests to it.
	directoryOrigin *url.URL
	directory       *http.Client
	// appWait, imageWait and directoryWait are the waits that the network asks
	// for, one for each server that the service calls with GET.
	appWait, imageWait, directoryWait wait
	// hosts makes the requests to the servers of accounts, and hostWaits are
	// their waits. repos counts the calls of FollowRecords.
	hosts     *http.Client
	hostWaits hostWaits
	repos     streamBounds
	// callerLookups holds one value for each lookup of Caller in progress.
	callerLookups chan struct{}
}

// New returns the read service.
func New(c Config) service.Service {
	if c.timing == (timing{}) {
		c.timing = defaultTiming
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	if c.Clock == nil {
		c.Clock = time.Now
	}
	if c.hosts == nil {
		c.hosts = newHostClient()
	}
	c.Network = c.Network.orBluesky()
	r := &reader{
		callerLookups:   make(chan struct{}, maxCallerLookups),
		hosts:           c.hosts,
		net:             c.Network,
		log:             c.Log,
		clock:           c.Clock,
		name:            c.Name,
		origin:          c.Origin,
		imageOrigin:     c.ImageOrigin,
		streamOrigin:    c.StreamOrigin,
		timing:          c.timing,
		directoryOrigin: c.DirectoryOrigin,
		directory:       newDirectoryClient(c.directoryTimeout),
		dialer: &http.Client{
			Transport:     &http.Transport{Proxy: nil},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		client: &http.Client{
			Timeout:       callTimeout,
			Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	failures := " Errors: invalid_argument for a body that does not fit the input, or a value out of its range; not_found when the AppView answers with status 400, as it does for a post or an account that it does not have; unavailable for a status other than 200 and 400, or while the service waits because " + c.Network.name + " asked it to (429, or 503 with Retry-After: the service then makes no call to the AppView, for any endpoint and any realm, until the time has passed, and the message says for about how many seconds more), or when the AppView refuses the connection or does not answer within 30 seconds; internal when an answer of status 200 is above 1 MiB or is not one JSON object."
	imageFailures := " Errors: invalid_argument for a body that does not fit the input, or a did or a cid that does not have its form, and the service makes no call; not_found when the image host answers with status 404; unavailable for another status than 200 and 404, or while the service waits because " + c.Network.name + " asked it to, by the same rule as for the AppView and with a wait of its own for the image host, or when the image host refuses the connection or does not answer within 30 seconds, or when its body cannot be read in full; internal when an answer of status 200 has a Content-Type that is not an image type, or when the answer of this endpoint is above 1 MiB."
	bounds := "The service bounds no rate of its own: the endpoints are"
	if c.Network.full {
		bounds = "Changes is one connection to Jetstream. SigningKey is one call to the directory of accounts, and so is Caller for a token that passes each check but the signature. FollowRecords is one call for the DID document of an account and one to the account's own server. The service bounds no rate of its own, and it bounds the calls at once of Changes, of FollowRecords and of the lookups of Caller only: the other endpoints are"
	}
	svc := service.Service{
		Name:        c.Name,
		Protocol:    c.Network.readProtocol,
		Description: "Reads public data of " + c.Network.name + ", with no account. Thread, Profile, Follows, Followers, AuthorFeed, Feed and Posts are each one query of the network's lexicons at one AppView, and each answer is the query's output, unchanged. Image is one call to the image host. Search and Profiles are each one such query as well. " + bounds + " limited only by the Linker's bound on the open calls of a task's socket and by the wait that " + c.Network.name + " asks for, so a caller that reads many accounts sets its own pace. The service states the status of the server's answer, and the cause of an unavailable, in the trailer Sealab-Facts for the Linker.",
		Endpoints: []service.Endpoint{
			{
				Name:        "Thread",
				Description: "Makes the query " + c.Network.id("feed.getPostThread") + " for one post: the post, its parents, and with a depth above 0 the replies below it. The AppView may give fewer replies than there are." + failures,
				Call: service.Typed(func(ctx context.Context, in threadInput) (threadAnswer, error) {
					height := defaultParentHeight
					if in.ParentHeight != nil {
						height = *in.ParentHeight
					}
					if height < 0 || height > maxParentHeight {
						return threadAnswer{}, service.Errorf(service.InvalidArgument, "parentHeight is %d, and it must be from 0 to %d", height, maxParentHeight)
					}
					depth := 0
					if in.Depth != nil {
						depth = *in.Depth
					}
					if depth < 0 || depth > maxDepth {
						return threadAnswer{}, service.Errorf(service.InvalidArgument, "depth is %d, and it must be from 0 to %d", depth, maxDepth)
					}
					q := url.Values{"uri": {in.URI}, "depth": {strconv.Itoa(depth)}, "parentHeight": {strconv.Itoa(height)}}
					a, err := r.get(ctx, c.Network.id("feed.getPostThread"), q)
					return threadAnswer{a}, err
				}),
			},
			{
				Name:        "Profile",
				Description: "Makes the query " + c.Network.id("actor.getProfile") + " for one account." + failures,
				Call: service.Typed(func(ctx context.Context, in profileInput) (profileAnswer, error) {
					a, err := r.get(ctx, c.Network.id("actor.getProfile"), url.Values{"actor": {in.Actor}})
					return profileAnswer{a}, err
				}),
			},
			{
				Name:        "Follows",
				Description: "Makes the query " + c.Network.id("graph.getFollows") + " for one account: the accounts that it follows, one page at a time." + failures,
				Call: service.Typed(func(ctx context.Context, in followsInput) (followsAnswer, error) {
					a, err := r.graph(ctx, c.Network.id("graph.getFollows"), in)
					return followsAnswer{a}, err
				}),
			},
			{
				Name:        "Followers",
				Description: "Makes the query " + c.Network.id("graph.getFollowers") + " for one account: the accounts that follow it, one page at a time." + failures,
				Call: service.Typed(func(ctx context.Context, in followsInput) (followersAnswer, error) {
					a, err := r.graph(ctx, c.Network.id("graph.getFollowers"), in)
					return followersAnswer{a}, err
				}),
			},
			{
				Name:        "AuthorFeed",
				Description: "Makes the query " + c.Network.id("feed.getAuthorFeed") + " for one account: the entries of its feed, one page at a time. filter is one of " + strings.Join(authorFeedFilters, ", ") + "; any other value is invalid_argument, and the service makes no call." + failures,
				Call: service.Typed(func(ctx context.Context, in authorFeedInput) (authorFeedAnswer, error) {
					q := url.Values{"actor": {in.Actor}}
					if in.Limit != nil {
						if *in.Limit < 1 || *in.Limit > maxLimit {
							return authorFeedAnswer{}, service.Errorf(service.InvalidArgument, "limit is %d, and it must be from 1 to %d", *in.Limit, maxLimit)
						}
						q.Set("limit", strconv.Itoa(*in.Limit))
					}
					if in.Cursor != "" {
						q.Set("cursor", in.Cursor)
					}
					if in.Filter != "" {
						if !slices.Contains(authorFeedFilters, in.Filter) {
							return authorFeedAnswer{}, service.Errorf(service.InvalidArgument, "filter is %q, and it must be one of %s", in.Filter, strings.Join(authorFeedFilters, ", "))
						}
						q.Set("filter", in.Filter)
					}
					a, err := r.get(ctx, c.Network.id("feed.getAuthorFeed"), q)
					return authorFeedAnswer{a}, err
				}),
			},
			{
				Name:        "Feed",
				Description: "Makes the query " + c.Network.id(feedQuery) + " for one feed that a feed generator makes: its entries, one page at a time. The service has no account, so a feed that needs one fails, or answers with a post that says so." + failures,
				Call: service.Typed(func(ctx context.Context, in feedInput) (feedAnswer, error) {
					q, err := in.query()
					if err != nil {
						return feedAnswer{}, err
					}
					a, err := r.get(ctx, c.Network.id(feedQuery), q)
					return feedAnswer{a}, err
				}),
			},
			{
				Name:        "Posts",
				Description: "Makes the query " + c.Network.id("feed.getPosts") + " for up to 25 posts, and gives each one that the AppView gives. Each uri must have the form at://DID/" + c.Network.id("feed.post") + "/TID, as for Like and Reply; any other form, and a count other than 1 to 25, is invalid_argument, and the service makes no call. A post that the AppView does not give is absent from the answer, and the call does not fail for it. The service sends uris as the parameter that repeats, once for each post, in the order of the body." + failures,
				Call: service.Typed(func(ctx context.Context, in postsInput) (postsAnswer, error) {
					if n := len(in.URIs); n < 1 || n > maxPosts {
						return postsAnswer{}, service.Errorf(service.InvalidArgument, "uris has %d posts, and it must have from 1 to %d", n, maxPosts)
					}
					for _, u := range in.URIs {
						if !c.Network.postURI.MatchString(u) {
							return postsAnswer{}, service.Errorf(service.InvalidArgument, "uri is %q, and it must have the form at://DID/%s/TID", u, c.Network.id("feed.post"))
						}
					}
					a, err := r.get(ctx, c.Network.id("feed.getPosts"), url.Values{"uris": in.URIs})
					return postsAnswer{a}, err
				}),
			},
			{
				Name:        "Image",
				Description: "Gets a small rendition of one image of a post from the image host: one GET of the path /img/" + c.Network.image + "/plain/DID/CID@jpeg, where DID is the did, and CID is the cid. The did must match did:plc:IDENTIFIER, with 24 characters of base32 in lower case for IDENTIFIER, or did:web:HOST. The cid must be the prefix b and 7 to 255 characters of base32 in lower case. The answer is mime, the media type of the image without parameters, and data, the image in base64." + imageFailures,
				Call: service.Typed(func(ctx context.Context, in imageInput) (imageAnswer, error) {
					if !didRE.MatchString(in.DID) {
						return imageAnswer{}, service.Errorf(service.InvalidArgument, "did is %q, and it must have the form did:plc:IDENTIFIER, with 24 characters of base32 in lower case for IDENTIFIER (or did:web:HOST)", in.DID)
					}
					if !cidRE.MatchString(in.CID) {
						return imageAnswer{}, service.Errorf(service.InvalidArgument, "cid is %q, and it must be the prefix b and 7 to 255 characters of base32 in lower case", in.CID)
					}
					return r.image(ctx, in)
				}),
			},
			{
				Name:        "Search",
				Description: "Makes the query " + c.Network.id("actor.searchActors") + ": the accounts that match a text, one page at a time. q is from 1 to 300 bytes." + failures,
				Call: service.Typed(func(ctx context.Context, in searchInput) (searchAnswer, error) {
					if n := len(in.Q); n < 1 || n > maxQuery {
						return searchAnswer{}, service.Errorf(service.InvalidArgument, "q has %d bytes, and it must have from 1 to %d", n, maxQuery)
					}
					q := url.Values{"q": {in.Q}}
					if in.Limit != nil {
						if *in.Limit < 1 || *in.Limit > maxLimit {
							return searchAnswer{}, service.Errorf(service.InvalidArgument, "limit is %d, and it must be from 1 to %d", *in.Limit, maxLimit)
						}
						q.Set("limit", strconv.Itoa(*in.Limit))
					}
					if in.Cursor != "" {
						q.Set("cursor", in.Cursor)
					}
					a, err := r.get(ctx, c.Network.id("actor.searchActors"), q)
					return searchAnswer{a}, err
				}),
			},
			{
				Name:        "Profiles",
				Description: "Makes the query " + c.Network.id("actor.getProfiles") + " for up to 25 accounts, and gives the profile of each one that the AppView gives. An account that the AppView does not give is absent from the answer, and the call does not fail for it. The service sends actors as the parameter that repeats, once for each account, in the order of the body." + failures,
				Call: service.Typed(func(ctx context.Context, in profilesInput) (profilesAnswer, error) {
					if n := len(in.Actors); n < 1 || n > maxActors {
						return profilesAnswer{}, service.Errorf(service.InvalidArgument, "actors has %d accounts, and it must have from 1 to %d", n, maxActors)
					}
					a, err := r.get(ctx, c.Network.id("actor.getProfiles"), url.Values{"actors": in.Actors})
					return profilesAnswer{a}, err
				}),
			},
		},
	}
	if c.Network.full {
		svc.Endpoints = append(svc.Endpoints, service.Endpoint{
			Name:        "Changes",
			Description: changesDescription,
			Call:        service.Stream(http.HandlerFunc(r.changes)),
		}, r.signingKeyEndpoint(), r.callerEndpoint(), r.followRecordsEndpoint())
	}
	return svc
}

// image makes one GET of the rendition of an image and returns its bytes.
func (r *reader) image(ctx context.Context, in imageInput) (imageAnswer, error) {
	u := *r.imageOrigin
	u.Path = "/img/" + r.net.image + "/plain/" + in.DID + "/" + in.CID + "@jpeg"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return imageAnswer{}, service.Errorf(service.Internal, "the request is not valid")
	}
	if err := r.refusal(ctx, &r.imageWait, "the image host"); err != nil {
		return imageAnswer{}, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		stateErrorType(ctx, errUpstream)
		return imageAnswer{}, service.Errorf(service.Unavailable, "the image host did not answer")
	}
	defer resp.Body.Close()
	stateStatus(ctx, resp.StatusCode)
	if err := r.asked(ctx, &r.imageWait, "the image host", resp); err != nil {
		return imageAnswer{}, err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return imageAnswer{}, service.Errorf(service.NotFound, "the image host has no such image")
	case resp.StatusCode != http.StatusOK:
		stateErrorType(ctx, errUpstream)
		return imageAnswer{}, service.Errorf(service.Unavailable, "the image host answered with the status %d", resp.StatusCode)
	}
	// A body above this size is above maxAnswer once it is in base64.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer/4*3+1))
	if err != nil {
		stateErrorType(ctx, errUpstream)
		return imageAnswer{}, service.Errorf(service.Unavailable, "the image host did not answer in full")
	}
	typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(typ, "image/") {
		return imageAnswer{}, service.Errorf(service.Internal, "the image host's answer is not of an image type")
	}
	out := imageAnswer{Mime: typ, Data: base64.StdEncoding.EncodeToString(body)}
	if enc, err := json.Marshal(out); err != nil || len(enc) > maxAnswer {
		return imageAnswer{}, service.Errorf(service.Internal, "the answer is above 1 MiB")
	}
	return out, nil
}

// graph makes one query of the graph of accounts, one page at a time.
func (r *reader) graph(ctx context.Context, query string, in followsInput) (answer, error) {
	q := url.Values{"actor": {in.Actor}}
	if in.Limit != nil {
		if *in.Limit < 1 || *in.Limit > maxLimit {
			return answer{}, service.Errorf(service.InvalidArgument, "limit is %d, and it must be from 1 to %d", *in.Limit, maxLimit)
		}
		q.Set("limit", strconv.Itoa(*in.Limit))
	}
	if in.Cursor != "" {
		q.Set("cursor", in.Cursor)
	}
	return r.get(ctx, query, q)
}

// get makes one GET of a query and returns its answer.
func (r *reader) get(ctx context.Context, query string, params url.Values) (answer, error) {
	u := *r.origin
	u.Path = "/xrpc/" + query
	u.RawQuery = params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return answer{}, service.Errorf(service.Internal, "the request is not valid")
	}
	req.Header.Set("Accept", "application/json")
	if err := r.refusal(ctx, &r.appWait, "the AppView"); err != nil {
		return answer{}, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		stateErrorType(ctx, errUpstream)
		return answer{}, service.Errorf(service.Unavailable, "the AppView did not answer")
	}
	defer resp.Body.Close()
	stateStatus(ctx, resp.StatusCode)
	if err := r.asked(ctx, &r.appWait, "the AppView", resp); err != nil {
		return answer{}, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	return answerOf(ctx, "the AppView", resp.StatusCode, body, err)
}

// The values of the fact error.type that the service states for an
// unavailable.
const (
	errBound    = "bound"
	errSignIn   = "sign-in"
	errUpstream = "upstream"
)

// stateStatus states upstream.status_code. The first statement of a key
// stays, so only the request that decides the call may state it.
func stateStatus(ctx context.Context, status int) {
	service.FactsOf(ctx).Add("upstream.status_code", strconv.Itoa(status))
}

// stateErrorType states error.type, which is one of errBound, errSignIn and
// errUpstream. It holds no name of a person or a post.
func stateErrorType(ctx context.Context, kind string) {
	service.FactsOf(ctx).Add("error.type", kind)
}

// answerOf maps the status and the body of a server's answer to the answer or
// to an error. who names the server in each message. readErr is the error of
// the read of the body, if any.
func answerOf(ctx context.Context, who string, status int, body []byte, readErr error) (answer, error) {
	switch {
	case status == http.StatusBadRequest:
		return answer{}, service.Errorf(service.NotFound, "%s refused the query with status 400%s", who, quoteError(body))
	case status != http.StatusOK:
		stateErrorType(ctx, errUpstream)
		return answer{}, service.Errorf(service.Unavailable, "%s answered with the status %d", who, status)
	case readErr != nil:
		stateErrorType(ctx, errUpstream)
		return answer{}, service.Errorf(service.Unavailable, "%s did not answer in full", who)
	case len(body) > maxAnswer:
		return answer{}, service.Errorf(service.Internal, "%s's answer is above 1 MiB", who)
	}
	obj, err := oneObject(body)
	if err != nil {
		return answer{}, service.Errorf(service.Internal, "%s's answer is not one JSON object", who)
	}
	return answer{obj}, nil
}

// oneObject returns body, compacted, when it is one JSON object and nothing
// else.
func oneObject(body []byte) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more than one value")
	}
	if raw[0] != '{' {
		return nil, errors.New("not an object")
	}
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// quoteError quotes the members error and message of the AppView's body, and
// returns "" when the body holds neither.
func quoteError(body []byte) string {
	var e struct{ Error, Message string }
	if json.Unmarshal(body, &e) != nil || e.Error == "" && e.Message == "" {
		return ""
	}
	return fmt.Sprintf(": %q %q", e.Error, e.Message)
}
