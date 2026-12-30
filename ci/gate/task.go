package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/service"
)

// waitSeconds is the longest that one Wait holds.
const waitSeconds = 60

// taskClient runs the tasks of the runs, in the realm directly below the
// gate's.
type taskClient struct {
	cfg  config
	http *http.Client
}

func newTaskClient(cfg config) *taskClient {
	return &taskClient{cfg: cfg, http: &http.Client{Transport: connectclient.New(cfg.Socket, "")}}
}

func isCode(err error, code string) bool {
	var e *service.Error
	return errors.As(err, &e) && e.Code == code
}

// post makes one call of the name at url, and returns the answer of a 200.
func (c *taskClient) post(ctx context.Context, url string, in any) ([]byte, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab"+url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, connectclient.MaxAnswer))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		if e := connectclient.DecodeError(answer); e != nil {
			return nil, e
		}
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return answer, nil
}

// call calls an endpoint of /sys/task, again and again while the Linker does
// not answer, as at its restart.
func (c *taskClient) call(ctx context.Context, endpoint string, in, out any) error {
	for pause := time.Second; ; pause = min(2*pause, 30*time.Second) {
		answer, err := c.post(ctx, "/sys/task/"+endpoint, in)
		var e *service.Error
		switch {
		case err == nil && out == nil:
			return nil
		case err == nil:
			return json.Unmarshal(answer, out)
		case errors.As(err, &e) && e.Code != service.Unavailable:
			return err
		}
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type taskRef struct {
	Realm string `json:"realm"`
	Task  string `json:"task"`
}

type taskAnswer struct {
	State string `json:"state"`
}

func (c *taskClient) ref(label string) taskRef { return taskRef{c.cfg.Realm, label} }

// state gives the state of the task, or not_found.
func (c *taskClient) state(ctx context.Context, label string) (string, error) {
	var a taskAnswer
	err := c.call(ctx, "Show", c.ref(label), &a)
	return a.State, err
}

// spawn starts the suite on the directory dir of a run. A task that has the
// label is that task.
func (c *taskClient) spawn(ctx context.Context, label, dir string) error {
	err := c.call(ctx, "Spawn", map[string]any{
		"realm":   c.cfg.Realm,
		"image":   c.cfg.Image,
		"label":   label,
		"args":    []string{filepath.Join(dir, binaryFile), "suite", dir},
		"env":     map[string]string{"GOCACHE": filepath.Join(c.cfg.Work, "gocache")},
		"workdir": filepath.Join(dir, srcDir),
	}, nil)
	if isCode(err, service.AlreadyExists) {
		return nil
	}
	return err
}

// wait waits for the end of the task, and gives its state.
func (c *taskClient) wait(ctx context.Context, label string) (string, error) {
	in := struct {
		taskRef
		Timeout int `json:"timeout_seconds"`
	}{c.ref(label), waitSeconds}
	for {
		var a taskAnswer
		if err := c.call(ctx, "Wait", in, &a); err != nil {
			return "", err
		}
		if a.State != "starting" && a.State != "running" {
			return a.State, nil
		}
	}
}

// said is the end of the log of the task, or "" when it cannot be read.
func (c *taskClient) said(ctx context.Context, label string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, _ := c.post(ctx, "/sys/task/Output", map[string]any{"realm": c.cfg.Realm, "task": label, "stream": "stderr", "lines": 40})
	return string(out)
}

func (c *taskClient) remove(ctx context.Context, label string) error {
	err := c.call(ctx, "Remove", c.ref(label), nil)
	if isCode(err, service.NotFound) {
		return nil
	}
	return err
}
