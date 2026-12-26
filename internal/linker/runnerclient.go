package linker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// RunnerClient is the part of the Runner that the Linker calls. An error that
// the Runner reports is a *service.Error; a Runner that cannot be reached is a
// *service.Error with the code "unavailable".
//
// Each call acts on a scope, which the Runner reads from the call's
// service.ScopeHeader. A call that the Linker makes for a client carries that
// client's realm path. A call for the Linker's own work, such as the watch of
// the tasks, the restore or a cleanup, carries the root's path, "/".
type RunnerClient interface {
	// Start starts a task directly below scope.
	Start(ctx context.Context, scope service.RealmPath, in runner.StartInput) error
	// StartForeground starts a task directly below scope, as Start does,
	// sends input as the task's standard input, and returns the Runner's
	// frames as the Runner writes them, after the head of the Runner's
	// answer. input may be nil. The request reads input until it ends or
	// until ctx ends or the caller closes the answer; a Read of input may
	// still wait then, and the caller ends it. Only ctx bounds the answer,
	// and the caller closes it. An answer that ends with an error was cut.
	StartForeground(ctx context.Context, scope service.RealmPath, in runner.StartInput, input io.Reader) (io.ReadCloser, error)
	// Make makes a realm with no task directly below scope.
	Make(ctx context.Context, scope service.RealmPath, in runner.MakeInput) error
	// Limit sets the limits of the realm id with no task directly below
	// scope, as Make gives them. It reports "not_found" when no such realm
	// is live.
	Limit(ctx context.Context, scope service.RealmPath, in runner.LimitInput) error
	// Stop ends the task id in scope and every task below it that is
	// starting or running, and leaves each readable. It reports whether
	// every end landed: false says that the Runner accepted the stop, and
	// it goes on. It reports "not_found" when nothing in scope has the id.
	Stop(ctx context.Context, scope service.RealmPath, id string) (bool, error)
	// Remove clears the task or the realm id in scope, which must not be a
	// task that is starting or running, with everything below it.
	Remove(ctx context.Context, scope service.RealmPath, id string) error
	// Get returns the task or the realm id in scope. With usage, a running
	// task has the figures of its memory and its processor.
	Get(ctx context.Context, scope service.RealmPath, id string, usage bool) (runner.Task, error)
	// List returns every task and realm in scope. With usage, each running
	// task has the figures of its memory and its processor.
	List(ctx context.Context, scope service.RealmPath, usage bool) ([]runner.Task, error)
	// Wait returns the changes of tasks in scope after cursor, or from now
	// for an empty cursor. The Runner holds the call for up to hold
	// seconds while none is ready, so ctx alone bounds it.
	Wait(ctx context.Context, scope service.RealmPath, cursor string, hold int) (runner.WaitOutput, error)
	// Volumes returns the name of each volume that the host offers now, and
	// by its name the directory of each that is made of one of the host's. The
	// key of one that a realm owns is the realm's path, "/" and the name.
	Volumes(ctx context.Context) ([]string, map[string]string, error)
	// MakeVolume makes a volume under name in scope, and RemoveVolume
	// removes it. In the root's scope the volume is one that the host
	// offers, and in a realm's scope one that the realm owns. directory,
	// when it is not nil, is the directory of the host that the volume is
	// made of. The Runner takes one in the root's scope alone, so the call
	// for a realm goes out in that scope and names the realm.
	MakeVolume(ctx context.Context, scope service.RealmPath, name string, directory *string) error
	RemoveVolume(ctx context.Context, scope service.RealmPath, name string) error
	// CheckTethers answers nil when each text is one rule of a tether. The Runner takes it
	// in the root's scope.
	CheckTethers(ctx context.Context, texts []string) error
	// Version returns the build of the Runner, and whether it has a path for
	// sealab-tether. The Runner takes it in the root's scope. An older Runner
	// reports "not_found".
	Version(ctx context.Context) (runner.VersionOutput, error)
}

// maxAnswer bounds the body of an answer from the Runner.
const maxAnswer = 1 << 20

type runnerClient struct {
	http *http.Client
	log  *slog.Logger
}

// NewRunnerClient returns a client that calls the Runner on the unix socket at
// the given path, with the contract of docs/realm-contract.md. It logs each
// call to log, which may be nil.
//
// The client sets no timeout of its own: a Wait is held by design, and the
// context of each call bounds it.
func NewRunnerClient(socket string, log *slog.Logger) RunnerClient {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &runnerClient{log: log, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		// One dial for each call, as in Upstream: a kept connection would
		// fail the first call after the Runner restarts, and a call is not
		// safe to send twice.
		DisableKeepAlives: true,
	}}}
}

func (c *runnerClient) Start(ctx context.Context, scope service.RealmPath, in runner.StartInput) error {
	return c.call(ctx, scope, "/"+runner.WriteService+"/Start", in, nil)
}

func (c *runnerClient) StartForeground(ctx context.Context, scope service.RealmPath, in runner.StartInput, input io.Reader) (io.ReadCloser, error) {
	path := "/" + runner.WriteService + "/StartForeground"
	start := time.Now()
	line, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	// The body is the object, a newline, and the input, in chunks: the
	// input has no length.
	body := io.Reader(bytes.NewReader(append(line, '\n')))
	if input != nil {
		body = io.MultiReader(body, input)
	}
	resp, err := c.postBody(ctx, scope, path, body, -1)
	status := 0
	if err == nil {
		status = resp.StatusCode
		if status != http.StatusOK {
			err = answerError(path, resp)
			resp.Body.Close()
		}
	}
	c.logCall(ctx, scope, path, status, err, start)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (c *runnerClient) Make(ctx context.Context, scope service.RealmPath, in runner.MakeInput) error {
	return c.call(ctx, scope, "/"+runner.WriteService+"/Make", in, nil)
}

func (c *runnerClient) Limit(ctx context.Context, scope service.RealmPath, in runner.LimitInput) error {
	return c.call(ctx, scope, "/"+runner.WriteService+"/Limit", in, nil)
}

func (c *runnerClient) Stop(ctx context.Context, scope service.RealmPath, id string) (bool, error) {
	var out struct {
		Done bool `json:"done"`
	}
	err := c.call(ctx, scope, "/"+runner.WriteService+"/Stop", idBody{id}, &out)
	return out.Done, err
}

func (c *runnerClient) Remove(ctx context.Context, scope service.RealmPath, id string) error {
	return c.call(ctx, scope, "/"+runner.WriteService+"/Remove", idBody{id}, nil)
}

func (c *runnerClient) Get(ctx context.Context, scope service.RealmPath, id string, usage bool) (runner.Task, error) {
	var out runner.Task
	in := struct {
		ID    string `json:"id"`
		Usage bool   `json:"usage,omitempty"`
	}{id, usage}
	err := c.call(ctx, scope, "/"+runner.ReadService+"/Get", in, &out)
	return out, err
}

func (c *runnerClient) List(ctx context.Context, scope service.RealmPath, usage bool) ([]runner.Task, error) {
	var out struct {
		Tasks []runner.Task `json:"tasks"`
	}
	in := struct {
		Usage bool `json:"usage,omitempty"`
	}{usage}
	err := c.call(ctx, scope, "/"+runner.ReadService+"/List", in, &out)
	return out.Tasks, err
}

func (c *runnerClient) Wait(ctx context.Context, scope service.RealmPath, cursor string, hold int) (runner.WaitOutput, error) {
	var out runner.WaitOutput
	err := c.call(ctx, scope, "/"+runner.ReadService+"/Wait", runner.WaitInput{Cursor: cursor, TimeoutSeconds: hold}, &out)
	return out, err
}

func (c *runnerClient) Volumes(ctx context.Context) ([]string, map[string]string, error) {
	var out struct {
		Volumes     []string          `json:"volumes"`
		Directories map[string]string `json:"directories"`
	}
	err := c.call(ctx, service.RootPath(), "/"+runner.ReadService+"/Volumes", struct{}{}, &out)
	return out.Volumes, out.Directories, err
}

func (c *runnerClient) MakeVolume(ctx context.Context, scope service.RealmPath, name string, directory *string) error {
	body := makeVolumeBody{Name: name, Directory: directory}
	if directory != nil && !scope.IsRoot() {
		// The Runner takes a directory in the root's scope alone.
		body.Realm, scope = scope.String(), service.RootPath()
	}
	return c.call(ctx, scope, "/"+runner.WriteService+"/MakeVolume", body, nil)
}

func (c *runnerClient) RemoveVolume(ctx context.Context, scope service.RealmPath, name string) error {
	return c.call(ctx, scope, "/"+runner.WriteService+"/RemoveVolume", nameBody{name}, nil)
}

func (c *runnerClient) CheckTethers(ctx context.Context, texts []string) error {
	return c.call(ctx, service.RootPath(), "/"+runner.WriteService+"/CheckTethers", checkBody{texts}, nil)
}

type checkBody struct {
	Tethers []string `json:"tethers"`
}

type makeVolumeBody struct {
	Name      string  `json:"name"`
	Realm     string  `json:"realm,omitempty"`
	Directory *string `json:"directory,omitempty"`
}

type nameBody struct {
	Name string `json:"name"`
}

type idBody struct {
	ID string `json:"id"`
}

// call posts in to path in scope, decodes the answer into out, which may be
// nil, and logs the call.
func (c *runnerClient) call(ctx context.Context, scope service.RealmPath, path string, in, out any) error {
	start := time.Now()
	status, err := c.do(ctx, scope, path, in, out)
	c.logCall(ctx, scope, path, status, err, start)
	return err
}

// logCall logs one call of the Runner: its status, or 0 when no answer came.
func (c *runnerClient) logCall(ctx context.Context, scope service.RealmPath, path string, status int, err error, start time.Time) {
	attrs := []slog.Attr{
		slog.String("endpoint", strings.TrimPrefix(path, "/")),
		slog.String("scope", scope.String()),
		slog.Int("status", status),
	}
	var e *service.Error
	if errors.As(err, &e) {
		attrs = append(attrs, slog.String("code", e.Code))
	} else if err != nil {
		attrs = append(attrs, slog.String("code", service.Internal))
	}
	attrs = append(attrs, slog.Int64("ms", time.Since(start).Milliseconds()))
	c.log.LogAttrs(ctx, slog.LevelInfo, "Runner call", attrs...)
}

// post sends in to path in scope and returns the head of the answer, whose
// body the caller closes. A Runner that cannot be reached is "unavailable".
func (c *runnerClient) post(ctx context.Context, scope service.RealmPath, path string, in any) (*http.Response, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return c.postBody(ctx, scope, path, bytes.NewReader(body), int64(len(body)))
}

// postBody sends body, of length bytes or -1 when it has no known length, to
// path in scope and returns the head of the answer, as post does.
func (c *runnerClient) postBody(ctx context.Context, scope service.RealmPath, path string, body io.Reader, length int64) (*http.Response, error) {
	if scope.IsZero() {
		return nil, fmt.Errorf("%s: a call to the Runner needs a scope", path)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab"+path, body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = length
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(service.ScopeHeader, scope.String())
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &service.Error{Code: service.Unavailable, Message: "the Runner cannot be reached"}
	}
	return resp, nil
}

// answerError reads the error that the Runner answered with a status other
// than 200.
func answerError(path string, resp *http.Response) error {
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return &service.Error{Code: service.Unavailable, Message: "the Runner's answer cannot be read"}
	}
	var e service.Error
	if json.Unmarshal(answer, &e) == nil && e.Code != "" {
		return &e
	}
	// An answer that is not an error of the contract is not a
	// *service.Error, so that its text never reaches a client.
	return fmt.Errorf("%s: the Runner answered %d without an error body", path, resp.StatusCode)
}

// do makes one call, and returns the HTTP status of the answer, or 0 when no
// answer came.
func (c *runnerClient) do(ctx context.Context, scope service.RealmPath, path string, in, out any) (int, error) {
	resp, err := c.post(ctx, scope, path, in)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, answerError(path, resp)
	}
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return resp.StatusCode, &service.Error{Code: service.Unavailable, Message: "the Runner's answer cannot be read"}
	}
	if out == nil {
		return resp.StatusCode, nil
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return resp.StatusCode, fmt.Errorf("%s: the Runner's answer does not decode: %w", path, err)
	}
	return resp.StatusCode, nil
}

func (c *runnerClient) Version(ctx context.Context) (runner.VersionOutput, error) {
	var out runner.VersionOutput
	err := c.call(ctx, service.RootPath(), "/"+runner.ReadService+"/Version", struct{}{}, &out)
	return out, err
}
