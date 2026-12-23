//go:build cgo

package label

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/servicetoken"
)

// The two paths of an appeal. They are on the public socket when the service
// has a service of the keys (Config.KeyService), and each does the same with
// another form of the answer.
const (
	appealPath = "/xrpc/tools.ozone.inbox.appealActionedSubject"
	reportPath = "/xrpc/com.atproto.moderation.createReport"
)

// The bounds of an appeal.
const (
	// maxBody is the most bytes of the body, and maxKeyAnswer of the head and
	// of the body of an answer of the service of the keys.
	maxBody      = 32 << 10
	maxKeyAnswer = 4 << 10
	// maxLookups is the most calls of the service of the keys at once.
	maxLookups = 4
	// defaultBodyTimeout bounds the time to read the body, after that of the
	// head, and defaultLookupTimeout a call of the service of the keys.
	defaultBodyTimeout   = 10 * time.Second
	defaultLookupTimeout = 10 * time.Second
)

// repoRef is the $type of a subject that is a whole account.
const repoRef = "com.atproto.admin.defs#repoRef"

// The reasons of a report that is an appeal.
var appealReasons = []string{"com.atproto.moderation.defs#reasonAppeal", "tools.ozone.report.defs#reasonAppeal"}

// newKeyClient returns the client of the service of the keys. Each of its
// connections is one of dial, whatever the address of a request says. It dials
// anew for each call, so a service that comes back is found. It takes no proxy
// from the environment and follows no redirect.
func newKeyClient(dial func(context.Context) (net.Conn, error), timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                  nil,
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: maxKeyAnswer,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dial(ctx)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// appeal serves the two paths.
func (l *Labeler) appeal(w http.ResponseWriter, r *http.Request) {
	// The server bounds the head alone. This deadline also ends what net/http
	// reads of a body that a refusal left, so it comes before each check. It
	// does not end a lookup: net/http clears it at the end of the body.
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(l.c.BodyTimeout)); err != nil {
		writeXRPCError(w, http.StatusInternalServerError, "InternalServerError", "the service cannot bound the time of the call")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeXRPCError(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "this path takes POST")
		return
	}
	out, no := l.takeAppeal(w, r)
	if no != nil {
		l.logAppealRefusal(no.name)
		writeXRPCError(w, no.status, no.name, "%s", no.message)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// takeAppeal makes each check in its order, and then excludes the account. The
// order matters: what costs the service or asks for a key comes after what
// a stranger cannot pass, and nothing before the last check changes the log.
func (l *Labeler) takeAppeal(w http.ResponseWriter, r *http.Request) (any, *refusal) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if tooBig := new(http.MaxBytesError); errors.As(err, &tooBig) {
		return nil, &refusal{http.StatusBadRequest, "InvalidRequest", "the body is above 32 KiB"}
	} else if err != nil {
		return nil, &refusal{http.StatusBadRequest, "InvalidRequest", "the body did not arrive in full and in time"}
	}
	body := servicetoken.Object(raw)
	if body == nil {
		return nil, &refusal{http.StatusBadRequest, "InvalidRequest", "the body must be one JSON object"}
	}

	tok, no := readToken(r.Header["Authorization"], l.c.DID, strings.TrimPrefix(r.URL.Path, "/xrpc/"), l.c.Now())
	if no != nil {
		return nil, no
	}

	reasonType, _ := body["reasonType"].(string)
	if r.URL.Path == reportPath && !contains(appealReasons, reasonType) {
		return nil, &refusal{http.StatusBadRequest, "InvalidRequest", "this labeler takes no report but an appeal: the reasonType must be reasonAppeal"}
	}
	if no := selfAppeal(body["subject"], tok.Issuer); no != nil {
		return nil, no
	}

	failed := &refusal{http.StatusInternalServerError, "InternalServerError", "the service cannot read or write its log"}
	// The check of a label comes before the lookup, so a stranger cannot make
	// the service ask for the key of any DID.
	if ok, err := l.store.appealable(r.Context(), tok.Issuer); err != nil {
		return nil, failed
	} else if !ok {
		return nil, &refusal{http.StatusForbidden, "NotAppealable", "the account has no label of this labeler"}
	}

	key, no := l.lookup(r.Context(), tok.Issuer)
	if no != nil {
		return nil, no
	}
	if bad := tok.Verify(key); bad != nil {
		return nil, badToken(bad.Name, bad.Message)
	}

	es, err := l.store.excludeAll(r.Context(), tok.Issuer, l.c.Values)
	if err != nil {
		return nil, failed
	}
	var last int64
	for _, e := range es {
		l.logChange(r.Context(), e, e.label.Val)
		last = e.seq
	}
	at := l.c.Now().UTC().Format(ctsLayout)
	if r.URL.Path == reportPath {
		return reportAnswer{last, reasonType, accountRef{repoRef, tok.Issuer}, tok.Issuer, at}, nil
	}
	return appealAnswer{
		Src: l.c.DID, Subject: accountRef{repoRef, tok.Issuer},
		Enforcement: enforcement{"none", []string{}},
		Appeal:      appealState{"resolved", "approved", "labelRemoved", at, at},
		IsRead:      true, CreatedAt: at, UpdatedAt: at,
	}, nil
}

// selfAppeal checks that the subject is the whole account of iss.
func selfAppeal(subject any, iss string) *refusal {
	m, _ := subject.(map[string]any)
	if typ, _ := m["$type"].(string); typ != repoRef {
		return &refusal{http.StatusBadRequest, "InvalidAppealSubject", "the subject must be an account, a repoRef: this labeler puts no label on a record"}
	}
	if did, _ := m["did"].(string); did != iss {
		return &refusal{http.StatusBadRequest, "InvalidAppealSubject", "the subject must be the account that signs the token"}
	}
	return nil
}

// lookup gets the key that signs for an account from the service of the keys.
// It keeps none: a key that the account changed or took back must not count.
// The answer comes from another program, so the labeler checks its form, and
// an account that the service does not find is one with no key.
func (l *Labeler) lookup(ctx context.Context, did string) (servicetoken.Key, *refusal) {
	select {
	case l.lookups <- struct{}{}:
		defer func() { <-l.lookups }()
	default:
		return servicetoken.Key{}, &refusal{http.StatusServiceUnavailable, "ServiceUnavailable", "the service checks as many appeals as it takes at once: try again later"}
	}
	body, err := json.Marshal(map[string]string{"did": did})
	if err != nil {
		return servicetoken.Key{}, noAnswer
	}
	// The host of the address is no address: each connection is to the socket.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab/"+l.c.KeyService+"/SigningKey", bytes.NewReader(body))
	if err != nil {
		return servicetoken.Key{}, noAnswer
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(service.ScopeHeader, service.RootPath().String())
	resp, err := l.keys.Do(req)
	if err != nil {
		return servicetoken.Key{}, noAnswer
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxKeyAnswer+1))
	if err != nil || len(raw) > maxKeyAnswer {
		return servicetoken.Key{}, noAnswer
	}
	answer := servicetoken.Object(raw)
	noKey := badToken("BadJwtSignature", "the account has no signing key that this labeler reads")
	switch resp.StatusCode {
	case http.StatusOK:
		text, ok := answer["key"].(string)
		if !ok {
			return servicetoken.Key{}, noAnswer
		}
		key, err := servicetoken.ParseKey(text)
		if err != nil {
			return servicetoken.Key{}, noKey
		}
		return key, nil
	case http.StatusNotFound:
		// "not found" alone is the answer of the Linker for a name that the
		// realm lacks, and of a service for an endpoint that it lacks. Neither
		// says a thing of the account.
		if code, _ := answer["code"].(string); code == service.NotFound && answer["message"] != "not found" {
			return servicetoken.Key{}, noKey
		}
	}
	return servicetoken.Key{}, noAnswer
}

// noAnswer is the refusal when the service of the keys cannot say which key an
// account has.
var noAnswer = &refusal{http.StatusBadGateway, "UpstreamFailure", "the service cannot look up the key of the account: try again later"}

// accountRef is a com.atproto.admin.defs#repoRef.
type accountRef struct {
	Type string `json:"$type"`
	DID  string `json:"did"`
}

// appealAnswer is a tools.ozone.inbox.defs#subjectView, which the app checks.
type appealAnswer struct {
	Src         string      `json:"src"`
	Subject     accountRef  `json:"subject"`
	Enforcement enforcement `json:"enforcement"`
	Appeal      appealState `json:"appeal"`
	IsRead      bool        `json:"isRead"`
	CreatedAt   string      `json:"createdAt"`
	UpdatedAt   string      `json:"updatedAt"`
}

type enforcement struct {
	State  string   `json:"state"`
	Labels []string `json:"labels"`
}

type appealState struct {
	State            string `json:"state"`
	Outcome          string `json:"outcome"`
	ResolutionAction string `json:"resolutionAction"`
	AppealedAt       string `json:"appealedAt"`
	ResolvedAt       string `json:"resolvedAt"`
}

// reportAnswer is the output of createReport. The service keeps no reports, so
// ID is the number of the last negation that the call wrote, or 0.
type reportAnswer struct {
	ID         int64      `json:"id"`
	ReasonType string     `json:"reasonType"`
	Subject    accountRef `json:"subject"`
	ReportedBy string     `json:"reportedBy"`
	CreatedAt  string     `json:"createdAt"`
}

// logAppealRefusal writes the line of a refused appeal, at most one in a
// minute. The reason is the name of the error, a word of the program.
func (l *Labeler) logAppealRefusal(reason string) {
	if l.c.Log != nil && l.due(&l.lastAppealRefusal) {
		l.c.Log.Info("appeal refused", slog.String("reason", reason))
	}
}
