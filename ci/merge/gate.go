package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
)

// brokeForm starts the message with which the gate says that a run of a commit
// broke, so that it could not tell. Each other error says that the gate is
// away.
const brokeForm = "the run of %s broke"

// gateAnswer is what the queue reads of an answer of Check.
type gateAnswer struct {
	Commit   string    `json:"commit"`
	Result   string    `json:"result"`
	Failures []Failure `json:"failures"`
	Flaky    []Failure `json:"flaky"`
	// Covers is nil, or its Host is, when the gate does not say what stays
	// for the host.
	Covers *struct {
		Host []string `json:"host"`
	} `json:"covers"`
}

// failedMain is what the queue reads of main_failed of List.
type failedMain struct {
	Commit   string    `json:"commit"`
	Failures []Failure `json:"failures"`
}

// listLimit is the most time of one call of List.
const listLimit = 10 * time.Second

// mainFailed gives the newest whole run of main when it failed, as List of the
// gate says it, and nil when it did not or the gate cannot say.
func (q *queue) mainFailed(ctx context.Context) *failedMain {
	ctx, cancel := context.WithTimeout(ctx, listLimit)
	defer cancel()
	var a struct {
		MainFailed *failedMain `json:"main_failed"`
	}
	if err := q.call(ctx, "/List", struct{}{}, &a); err != nil {
		q.logger.Warn("the gate cannot say whether main fails", slog.Any("error", err))
		return nil
	}
	return a.MainFailed
}

// check calls Check of the gate, which holds the call until the result of the
// commit is there. With first it goes ahead of the calls of teams, for a merge
// holds each branch behind it.
func (q *queue) check(ctx context.Context, commit string) (gateAnswer, error) {
	var a gateAnswer
	return a, q.call(ctx, "/Check", map[string]any{"commit": commit, "first": true}, &a)
}

// call calls an endpoint of the gate, and reads its answer into out.
func (q *queue) call(ctx context.Context, endpoint string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	url := q.cfg.Gate + endpoint
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab"+url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := q.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, connectclient.MaxAnswer))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		if e := connectclient.DecodeError(answer); e != nil {
			return e
		}
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return json.Unmarshal(answer, out)
}
