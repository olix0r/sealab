//go:build cgo

package label

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// The two paths of an appeal. They are on the public socket when the service
// has a directory, and each does the same with another form of the answer.
const (
	appealPath = "/xrpc/tools.ozone.inbox.appealActionedSubject"
	reportPath = "/xrpc/com.atproto.moderation.createReport"
)

// DefaultDirectory is the directory of the accounts of the form did:plc.
const DefaultDirectory = "https://plc.directory"

// The bounds of an appeal.
const (
	// maxBody is the most bytes of the body, and maxDocument of the head and
	// of the body of the directory's answer.
	maxBody     = 32 << 10
	maxDocument = 64 << 10
	// maxLookups is the most requests to the directory at once.
	maxLookups = 4
	// defaultBodyTimeout bounds the time to read the body, after that of the
	// head, and defaultLookupTimeout a request to the directory.
	defaultBodyTimeout   = 10 * time.Second
	defaultLookupTimeout = 10 * time.Second
)

// repoRef is the $type of a subject that is a whole account.
const repoRef = "com.atproto.admin.defs#repoRef"

// The reasons of a report that is an appeal.
var appealReasons = []string{"com.atproto.moderation.defs#reasonAppeal", "tools.ozone.report.defs#reasonAppeal"}

// newDirectoryClient returns the client of the directory. It takes no proxy
// from the environment and follows no redirect, so it calls one origin alone.
func newDirectoryClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true, MaxResponseHeaderBytes: maxDocument},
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
// order matters: what costs the service or asks the directory comes after what
// a stranger cannot pass, and nothing before the last check changes the log.
func (l *Labeler) takeAppeal(w http.ResponseWriter, r *http.Request) (any, *refusal) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if tooBig := new(http.MaxBytesError); errors.As(err, &tooBig) {
		return nil, &refusal{http.StatusBadRequest, "InvalidRequest", "the body is above 32 KiB"}
	} else if err != nil {
		return nil, &refusal{http.StatusBadRequest, "InvalidRequest", "the body did not arrive in full and in time"}
	}
	body := objectOf(raw)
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
	if no := selfAppeal(body["subject"], tok.iss); no != nil {
		return nil, no
	}

	failed := &refusal{http.StatusInternalServerError, "InternalServerError", "the service cannot read or write its log"}
	// The check of a label comes before the lookup, so a stranger cannot make
	// the service ask the directory for any DID.
	if ok, err := l.store.appealable(r.Context(), tok.iss); err != nil {
		return nil, failed
	} else if !ok {
		return nil, &refusal{http.StatusForbidden, "NotAppealable", "the account has no label of this labeler"}
	}

	doc, no := l.lookup(r.Context(), tok.iss)
	if no != nil {
		return nil, no
	}
	key, no := signingKeyOf(doc, tok.iss)
	if no != nil {
		return nil, no
	}
	if !key.verify(tok.alg, tok.signed, tok.sig) {
		return nil, badToken("BadJwtSignature", "the signature of the token is not one of the account's signing key")
	}

	es, err := l.store.excludeAll(r.Context(), tok.iss, l.c.Values)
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
		return reportAnswer{last, reasonType, accountRef{repoRef, tok.iss}, tok.iss, at}, nil
	}
	return appealAnswer{
		Src: l.c.DID, Subject: accountRef{repoRef, tok.iss},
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

// lookup gets the DID document of an account. It keeps none: a key that the
// account changed or took back must not count.
func (l *Labeler) lookup(ctx context.Context, did string) ([]byte, *refusal) {
	select {
	case l.lookups <- struct{}{}:
		defer func() { <-l.lookups }()
	default:
		return nil, &refusal{http.StatusServiceUnavailable, "ServiceUnavailable", "the service checks as many appeals as it takes at once: try again later"}
	}
	u := *l.c.Directory
	u.Path = "/" + did
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, badDirectory
	}
	req.Header.Set("Accept", "application/did+ld+json,application/json")
	resp, err := l.directory.Do(req)
	if err != nil {
		return nil, badDirectory
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, badDirectory
	}
	doc, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	if err != nil || len(doc) > maxDocument {
		return nil, badDirectory
	}
	return doc, nil
}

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
