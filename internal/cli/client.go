package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/service"
)

// The transport of the command line: one request on one realm socket, as
// docs/realm-contract.md, "Requests", defines it.

// containerSocket is where a client inside a container finds its realm.
var containerSocket = "/run/sealab/sealab.sock"

// hostSocketTail is the path of the Linker's socket below the user runtime
// directory.
var hostSocketTail = filepath.Join("sealab", "linker", "linker.sock")

// socketPath chooses the realm's socket: SEALAB_SOCKET, then the container
// path if it exists, then the Linker's socket below the user runtime
// directory, which is the host's.
func socketPath(getenv Getenv) (string, error) {
	if v, ok := getenv("SEALAB_SOCKET"); ok && v != "" {
		return v, nil
	}
	if _, err := os.Stat(containerSocket); err == nil {
		return containerSocket, nil
	}
	if v, ok := getenv("XDG_RUNTIME_DIR"); ok && v != "" {
		return filepath.Join(v, hostSocketTail), nil
	}
	return "", failf("unavailable", "no socket: neither SEALAB_SOCKET nor XDG_RUNTIME_DIR is set, and %s does not exist", containerSocket)
}

// maxAnswer bounds an answer that a client reads.
const maxAnswer = connectclient.MaxAnswer

// isTerminal reports whether w is a character device, such as a terminal.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// outputWidth is the width in columns that prose is wrapped to: the width of
// the terminal when w is one that says its width, and 80 otherwise.
func outputWidth(w io.Writer, getenv Getenv) int {
	if n := terminalWidth(w, getenv); n > 0 {
		return n
	}
	return 80
}

// terminalWidth is the width in columns of the terminal that w is, or 0 when w
// is no terminal or its width is not known. A terminal's width is COLUMNS when
// it holds a number above zero, and else the size that the terminal reports.
func terminalWidth(w io.Writer, getenv Getenv) int {
	if !isTerminal(w) {
		return 0
	}
	if v, ok := getenv("COLUMNS"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			return n
		}
	}
	return terminalColumns(w.(*os.File))
}

// printRaw prints an answer as received, with a final newline.
func printRaw(w io.Writer, answer []byte) error {
	if _, err := w.Write(answer); err != nil {
		return err
	}
	if !bytes.HasSuffix(answer, []byte("\n")) {
		_, err := fmt.Fprintln(w)
		return err
	}
	return nil
}

// printAnswer prints a response body. A JSON answer is indented with two
// spaces when indent is true and is one line otherwise. Anything else is
// printed as received. It returns the error of the write.
func printAnswer(w io.Writer, answer []byte, indent bool) error {
	var b bytes.Buffer
	var err error
	if indent {
		err = json.Indent(&b, bytes.TrimSpace(answer), "", "  ")
	} else {
		err = json.Compact(&b, bytes.TrimSpace(answer))
	}
	if err == nil {
		return printRaw(w, b.Bytes())
	}
	return printRaw(w, answer)
}

// newClient returns the client of one request on socket, with a timeout for
// the whole request when timeout is above 0. It follows no redirect: a realm's
// socket never answers with one, and a redirect from a service would send the
// client to a path of the service's choosing.
func newClient(socket string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives: true,
			// The client asks for no encoding, so that an answer reaches
			// standard output as the service wrote it.
			DisableCompression: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type traceParentKey struct{}

// withTraceParent returns ctx with the trace context that the environment
// names in service.TraceEnv, for each request of the command. The variable is
// the carrier of a trace context from a program to the program it starts, so
// a command that a traced program runs makes its calls in that program's
// trace. The Linker takes a header that is no trace context of version 00 as
// none, so such a value is not sent.
func withTraceParent(ctx context.Context, getenv Getenv) context.Context {
	v, _ := getenv(service.TraceEnv)
	if _, ok := service.ParseTraceParent([]string{v}); !ok {
		return ctx
	}
	return context.WithValue(ctx, traceParentKey{}, v)
}

// withConnect returns ctx with the client of connect/v1 that the switch in the
// environment turns on. ctx is one that withTraceParent made.
func withConnect(ctx context.Context, getenv Getenv) context.Context {
	if v, _ := getenv(connectclient.SwitchEnv); !connectclient.Enabled(v) {
		return ctx
	}
	tp, _ := ctx.Value(traceParentKey{}).(string)
	return connectclient.With(ctx, tp)
}

// clientFor is newClient, on a connection of connect/v1 to the service of each
// request when ctx has the switch on.
func clientFor(ctx context.Context, socket string, timeout time.Duration) *http.Client {
	c := newClient(socket, timeout)
	if connect := connectclient.From(ctx, socket); connect != nil {
		c.Transport = connect
	}
	return c
}

// sendTraceParent sets the trace header of req from its context. Each place
// that makes a request calls it; the transport cannot, because newRunClient
// takes the transport of newClient as it is.
func sendTraceParent(req *http.Request) {
	if v, ok := req.Context().Value(traceParentKey{}).(string); ok {
		req.Header.Set(service.TraceHeader, v)
	}
}

// redirected returns the error of a redirect, or nil when resp is none.
func redirected(socket string, resp *http.Response) error {
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("the socket %s answered %d, a redirect, and the client follows none", socket, resp.StatusCode)
	}
	return nil
}

// doContext sends one request on the unix socket and returns the body of a
// 200 answer; any other answer is an *apiError. timeout, when above 0, bounds
// the whole request: a request that the server holds needs a timeout longer
// than the hold.
func doContext(ctx context.Context, timeout time.Duration, socket, method, path string, body []byte) ([]byte, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://sealab"+path, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	sendTraceParent(req)
	resp, err := clientFor(ctx, socket, timeout).Do(req)
	if err != nil {
		return nil, unreachable(socket, err)
	}
	defer resp.Body.Close()
	if err := redirected(socket, resp); err != nil {
		return nil, err
	}
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return nil, err
	}
	if len(answer) > maxAnswer {
		return nil, fmt.Errorf("the answer of %s is larger than %d MiB", path, maxAnswer>>20)
	}
	if resp.StatusCode == http.StatusOK {
		return answer, nil
	}
	if e := errorOf(answer); e != nil {
		return nil, e
	}
	return nil, fmt.Errorf("the socket %s answered %d without an error body", socket, resp.StatusCode)
}

// errorOf returns the error that answer holds in the shape of
// docs/realm-contract.md, "Errors", or nil (see connectclient.DecodeError). A
// code that the client does not know is internal.
func errorOf(answer []byte) *apiError {
	d := connectclient.DecodeError(answer)
	if d == nil {
		return nil
	}
	e := apiError{Code: d.Code, Message: d.Message}
	switch e.Code {
	case "invalid_argument", "not_found", "already_exists", "internal", "unavailable", "unknown":
	default:
		e.Message = fmt.Sprintf("%s (code %q)", e.Message, e.Code)
		e.Code = "internal"
	}
	return &e
}

// maxErrorPeek bounds the part of an answer other than 200 that callStream
// reads to tell an error of the socket from an answer of the format.
const maxErrorPeek = connectclient.MaxErrorBody

// callStream calls an endpoint without schemas: it sends src as the body, or
// no body when src is nil, and copies the answer to stdout as it arrives. It
// holds neither, so neither has a limit. It says that the body is JSON when
// holdsJSON finds it so. An answer other than 200 that is an error in the
// shape of docs/realm-contract.md, "Errors", is an *apiError; any other is
// copied too, and the call fails with its status.
// It calls head with an answer of 200 before it copies the first byte, when
// head is not nil.
func callStream(ctx context.Context, socket, path string, src *bodySource, stdout io.Writer, head func(*http.Response)) error {
	body, length := io.Reader(http.NoBody), int64(0)
	if src != nil {
		body, length = src.r, src.length
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab"+path, body)
	if err != nil {
		return err
	}
	// A known length goes out as Content-Length, and any other body in
	// chunks.
	req.ContentLength = length
	isJSON, err := holdsJSON(src)
	if err != nil {
		return err
	}
	if isJSON {
		req.Header.Set("Content-Type", "application/json")
	}
	sendTraceParent(req)
	resp, err := clientFor(ctx, socket, 0).Do(req)
	if err != nil {
		return unreachable(socket, err)
	}
	defer resp.Body.Close()
	if err := redirected(socket, resp); err != nil {
		return err
	}
	answer := io.Reader(resp.Body)
	if resp.StatusCode == http.StatusOK && head != nil {
		head(resp)
	}
	if resp.StatusCode != http.StatusOK {
		// An error in the shape is a JSON object, which the Linker and
		// service.WriteError write with nothing before it. Any other
		// answer is copied as it arrives.
		br := bufio.NewReader(resp.Body)
		answer = br
		if first, err := br.Peek(1); err == nil && first[0] == '{' {
			peek, err := io.ReadAll(io.LimitReader(br, maxErrorPeek+1))
			if err == nil && len(peek) <= maxErrorPeek {
				if e := errorOf(peek); e != nil {
					return e
				}
			}
			answer = io.MultiReader(bytes.NewReader(peek), br)
		}
	}
	n, err := io.Copy(stdout, answer)
	if err != nil {
		return fmt.Errorf("the answer of %s was cut after %d bytes: %w", path, n, err)
	}
	if resp.StatusCode != http.StatusOK {
		return failf("internal", "%s answered status %d, and its answer is above", strings.TrimPrefix(path, "/"), resp.StatusCode)
	}
	return nil
}

// holdsJSON reports whether src is one JSON value, and leaves src where it
// was. It reads only a body with a known length: a look at a stream delays the
// request until the stream gives its bytes, and keeps them in memory.
// SkipValue and ReadToken hold one string, one number or one run of white
// space at a time, and not the whole value.
func holdsJSON(src *bodySource) (bool, error) {
	if src == nil || src.length <= 0 {
		return false, nil
	}
	r, ok := src.r.(io.ReadSeeker)
	if !ok {
		return false, nil
	}
	start, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return false, nil
	}
	// A name that an object holds twice is JSON too, and the decoder keeps no
	// names when it allows one. The escape of a lone surrogate is JSON too,
	// and the decoder takes it only when it allows invalid UTF-8.
	d := jsontext.NewDecoder(r, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	one := d.SkipValue() == nil
	if one {
		_, err := d.ReadToken()
		one = err == io.EOF
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return false, failf("invalid_argument", "cannot read the body %s: %v", src.what, err)
	}
	return one, nil
}

// unreachable is the error of a socket that does not answer. ctx's own end
// passes as it is.
func unreachable(socket string, err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	return &cliError{code: "unavailable", msg: fmt.Sprintf("cannot reach the socket %s: %v", socket, err), exit: 1, unreached: true}
}
