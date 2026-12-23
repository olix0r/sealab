package bsky

import (
	"context"
	"net/url"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// notificationsQuery is the query of the endpoint Notifications, below the
// prefix of the network. This is a belief that nobody checked against a real
// server: the server of an account of Bluesky passes this query on to the
// AppView for the account, with no header of atproto-proxy. For Delvetown the
// header names the AppView (Network.proxy).
const notificationsQuery = "notification.listNotifications"

type accountInput struct{}

type accountAnswer struct {
	DID    string `json:"did" jsonschema:"The account's DID."`
	Handle string `json:"handle" jsonschema:"The account's handle."`
}

type notificationsInput struct {
	Limit  *int   `json:"limit,omitempty" jsonschema:"How many notifications to return at most, from 1 to 100. Absent: the server's own default."`
	Cursor string `json:"cursor,omitempty" jsonschema:"The cursor of an earlier answer, to read the next page. Absent: the first page."`
}

// notificationsAnswer promotes MarshalJSON from answer.
type notificationsAnswer struct{ answer }

func (notificationsAnswer) JSONSchema() *jsonschema.Schema { return outputSchema(notificationsQuery) }

// readEndpoints returns the endpoints Account, Notifications, WaitNotifications
// and Feed, which read through the session sess, for an account of the network n.
func readEndpoints(sess *Session, n Network) []service.Endpoint {
	const failures = " Errors: invalid_argument for a body that does not fit the input, or a value out of its range; not_found when the server answers with status 400; unavailable when the session has no sign-in, because the key file cannot serve or the server refuses the sign-in, when the server answers with a status other than 200 and 400, or when it refuses the connection or does not answer within 30 seconds; internal when an answer of status 200 is above 1 MiB or is not one JSON object."
	return []service.Endpoint{
		{
			Name:        "Account",
			Description: "Gives the did and the handle of the account that the service signs in to. It takes an empty body. Errors: invalid_argument for a body that is not the empty object; unavailable when the session has no sign-in, because the key file cannot serve, the server refuses the sign-in, or the server does not answer.",
			Call: service.Typed(func(ctx context.Context, _ accountInput) (accountAnswer, error) {
				if sess == nil {
					return accountAnswer{}, service.Errorf(service.Unavailable, "the service has no session")
				}
				did, handle, err := sess.Account(ctx)
				return accountAnswer{DID: did, Handle: handle}, err
			}),
		},
		{
			Name:        "Notifications",
			Description: "Makes the query " + n.id(notificationsQuery) + " for the account: its notifications, one page at a time." + failures,
			Call: service.Typed(func(ctx context.Context, in notificationsInput) (notificationsAnswer, error) {
				q := url.Values{}
				if in.Limit != nil {
					if *in.Limit < 1 || *in.Limit > maxLimit {
						return notificationsAnswer{}, service.Errorf(service.InvalidArgument, "limit is %d, and it must be from 1 to %d", *in.Limit, maxLimit)
					}
					q.Set("limit", strconv.Itoa(*in.Limit))
				}
				if in.Cursor != "" {
					q.Set("cursor", in.Cursor)
				}
				if sess == nil {
					return notificationsAnswer{}, service.Errorf(service.Unavailable, "the service has no session")
				}
				status, body, err := sess.Query(ctx, n.id(notificationsQuery), q, n.proxy)
				if err != nil {
					return notificationsAnswer{}, err
				}
				a, err := answerOf(ctx, "the server", status, body, nil)
				return notificationsAnswer{a}, err
			}),
		},
		waitEndpoint(sess, n),
		{
			Name:        "Feed",
			Description: "Makes the query " + n.id(feedQuery) + " as the account, for one feed that a feed generator makes: its entries, one page at a time. A feed can make other entries for each account. The operator of the feed learns which account asks." + failures,
			Call: service.Typed(func(ctx context.Context, in feedInput) (feedAnswer, error) {
				q, err := in.query()
				if err != nil {
					return feedAnswer{}, err
				}
				if sess == nil {
					return feedAnswer{}, service.Errorf(service.Unavailable, "the service has no session")
				}
				status, body, err := sess.Query(ctx, n.id(feedQuery), q, n.proxy)
				if err != nil {
					return feedAnswer{}, err
				}
				a, err := answerOf(ctx, "the server", status, body, nil)
				return feedAnswer{a}, err
			}),
		},
	}
}
