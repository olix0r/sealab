package bsky

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// signInHold is how long the session makes no sign-in after a sign-in fails.
// The server bounds the sign-ins of an account in a day, and a refused or
// repeated sign-in must not spend that bound.
const signInHold = 60 * time.Second

// SessionConfig is the configuration of a Session.
type SessionConfig struct {
	// Origin is the account's server, from ParseOrigin.
	Origin *url.URL
	// Account is the identifier that the sign-in sends: the handle.
	Account string
	// KeyFile is the path of the file that holds the app password.
	KeyFile string
	// Log receives one line for each sign-in and each refresh.
	Log *slog.Logger
}

// Session is the account's session with its server. It holds the tokens in
// memory, signs in at the first call, and renews the tokens when the server
// refuses the access token as expired.
//
// The password is read from the key file at each sign-in and kept in no
// field. No log line, error or answer of the session holds the password or a
// token: each log line takes its values from a named source.
type Session struct {
	origin  *url.URL
	account string
	keyFile string
	log     *slog.Logger
	client  *http.Client

	// mu guards the fields below, and it is held across each sign-in and
	// each refresh, so that the session makes one at a time.
	mu       sync.Mutex
	access   string
	refresh  string
	did      string
	handle   string
	failedAt time.Time // the time of the last failed sign-in; zero for none
}

// NewSession returns a session. It sends no request.
func NewSession(c SessionConfig) *Session {
	return &Session{
		origin:  c.Origin,
		account: c.Account,
		keyFile: c.KeyFile,
		log:     c.Log,
		client: &http.Client{
			Timeout:       callTimeout,
			Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Account returns the did and the handle that the sign-in gave. It signs in
// when the session has no tokens.
func (s *Session) Account(ctx context.Context) (did, handle string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access == "" {
		if err := s.signIn(ctx); err != nil {
			return "", "", err
		}
	}
	return s.did, s.handle, nil
}

// Call sends one request to ORIGIN/xrpc/NSID with the access token, and
// returns the status and at most maxAnswer+1 bytes of the answer. When the
// server refuses the token as expired, Call renews the tokens and sends the
// request once more, and returns that answer whatever it is. A non-nil body
// goes as JSON. Call returns the code unavailable only when the session has no
// tokens, when the server does not answer, or when the answer is not in full;
// a request that is not valid is internal. When the request may have reached
// the server and the answer fails, the error is a sentError.
func (s *Session) Call(ctx context.Context, method, nsid string, query url.Values, body []byte) (int, []byte, error) {
	return s.call(ctx, method, nsid, query, body, "")
}

// Query sends one GET as Call does. A proxy that is not "" goes as the header
// atproto-proxy, which names the service that the account's server asks.
func (s *Session) Query(ctx context.Context, nsid string, query url.Values, proxy string) (int, []byte, error) {
	return s.call(ctx, http.MethodGet, nsid, query, nil, proxy)
}

func (s *Session) call(ctx context.Context, method, nsid string, query url.Values, body []byte, proxy string) (int, []byte, error) {
	token, err := s.token(ctx)
	if err != nil {
		return 0, nil, err
	}
	status, ans, sent, err := s.send(ctx, method, nsid, query, body, token, proxy)
	if err == nil && expired(status, ans) {
		if token, err = s.renew(ctx, token); err != nil {
			return 0, nil, err
		}
		status, ans, sent, err = s.send(ctx, method, nsid, query, body, token, proxy)
	}
	if err != nil {
		stateErrorType(ctx, errUpstream)
		var e *service.Error
		if sent && errors.As(err, &e) {
			err = sentError{e}
		}
	} else {
		stateStatus(ctx, status)
	}
	return status, ans, err
}

// sentError is the error of a request that may have reached the server, and
// whose answer failed. It unwraps to the unavailable of send, so that a caller
// that does not tell the two apart sees that code.
type sentError struct{ cause *service.Error }

func (e sentError) Error() string { return e.cause.Error() }
func (e sentError) Unwrap() error { return e.cause }

// expired reports whether a status and a body are the server's refusal of an
// access token as expired. This is a belief that nobody checked against a
// real server: it answers with status 400 and the member error equal to
// ExpiredToken.
func expired(status int, body []byte) bool {
	var e struct{ Error string }
	return status == http.StatusBadRequest && json.Unmarshal(body, &e) == nil && e.Error == "ExpiredToken"
}

// token returns the access token, and signs in when the session has none.
func (s *Session) token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access == "" {
		if err := s.signIn(ctx); err != nil {
			return "", err
		}
	}
	return s.access, nil
}

// renew returns a valid access token after the server refused stale. When
// another call has already replaced stale, it returns the newer token.
// Otherwise it refreshes, and signs in again when the refresh fails.
func (s *Session) renew(ctx context.Context, stale string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access != stale && s.access != "" {
		return s.access, nil
	}
	if s.refresh != "" {
		status, body, _, err := s.send(ctx, http.MethodPost, "com.atproto.server.refreshSession", nil, nil, s.refresh, "")
		var r struct{ AccessJwt, RefreshJwt string }
		if err == nil && status == http.StatusOK && len(body) <= maxAnswer && json.Unmarshal(body, &r) == nil && r.AccessJwt != "" && r.RefreshJwt != "" {
			s.access, s.refresh = r.AccessJwt, r.RefreshJwt
			s.log.Info("the session refreshed its tokens")
			return s.access, nil
		}
		s.log.Warn("the session could not refresh its tokens", slog.Int("status", status))
	}
	if err := s.signIn(ctx); err != nil {
		return "", err
	}
	return s.access, nil
}

// signIn makes the session's one sign-in. The caller holds mu. It makes no
// request within signInHold of a failed sign-in. A sign-in drops the old
// tokens first, so that a failed one leaves none.
func (s *Session) signIn(ctx context.Context) error {
	if !s.failedAt.IsZero() && time.Since(s.failedAt) < signInHold {
		stateErrorType(ctx, errSignIn)
		return service.Errorf(service.Unavailable, "the account's last sign-in failed, and the session waits %d seconds before the next", int(signInHold/time.Second))
	}
	err := s.signInOnce(ctx)
	if err != nil {
		s.failedAt = time.Now()
	}
	return err
}

// signInOnce sends the sign-in and keeps its tokens. The caller holds mu.
func (s *Session) signInOnce(ctx context.Context) error {
	s.access, s.refresh = "", ""
	password, err := inference.ReadKey(s.keyFile)
	if err != nil {
		s.log.Warn("the sign-in failed: the key file cannot serve", slog.String("reason", err.Error()))
		stateErrorType(ctx, errSignIn)
		return service.Errorf(service.Unavailable, "the sign-in failed: %v", err)
	}
	req, err := json.Marshal(map[string]string{"identifier": s.account, "password": string(password)})
	if err != nil {
		return service.Errorf(service.Internal, "the sign-in request is not valid")
	}
	status, body, _, err := s.send(ctx, http.MethodPost, "com.atproto.server.createSession", nil, req, "", "")
	if err != nil {
		s.log.Warn("the sign-in failed: the server did not answer")
		stateErrorType(ctx, errUpstream)
		return err
	}
	var r struct{ AccessJwt, RefreshJwt, Did, Handle string }
	if status != http.StatusOK {
		q := quoteError(body)
		s.log.Warn("the sign-in failed", slog.Int("status", status), slog.String("refusal", q))
		stateStatus(ctx, status)
		stateErrorType(ctx, errSignIn)
		return service.Errorf(service.Unavailable, "the server refused the sign-in with status %d%s", status, q)
	}
	if len(body) > maxAnswer || json.Unmarshal(body, &r) != nil || r.AccessJwt == "" || r.RefreshJwt == "" || r.Did == "" || r.Handle == "" {
		s.log.Warn("the sign-in failed: the answer lacks a member", slog.Int("status", status))
		stateStatus(ctx, status)
		stateErrorType(ctx, errSignIn)
		return service.Errorf(service.Unavailable, "the server's answer to the sign-in lacks a member")
	}
	s.access, s.refresh, s.did, s.handle = r.AccessJwt, r.RefreshJwt, r.Did, r.Handle
	s.failedAt = time.Time{}
	s.log.Info("the session signed in", slog.String("handle", s.handle), slog.String("did", s.did))
	return nil
}

// send makes one request and reads at most maxAnswer+1 bytes of the answer.
// Its errors name no header and no body. sent is true when the session had a
// connection to the server, so that the server may have got the request: a
// refused connection leaves it false, and a time-out after the connection does
// not.
func (s *Session) send(ctx context.Context, method, nsid string, query url.Values, body []byte, token, proxy string) (status int, ans []byte, sent bool, err error) {
	u := *s.origin
	u.Path = "/xrpc/" + nsid
	u.RawQuery = query.Encode()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { sent = true }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), method, u.String(), rd)
	if err != nil {
		return 0, nil, false, service.Errorf(service.Internal, "the request is not valid")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if proxy != "" {
		req.Header.Set("atproto-proxy", proxy)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, sent, service.Errorf(service.Unavailable, "the server did not answer")
	}
	defer resp.Body.Close()
	ans, err = io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return 0, nil, true, service.Errorf(service.Unavailable, "the server did not answer in full")
	}
	return resp.StatusCode, ans, true, nil
}
