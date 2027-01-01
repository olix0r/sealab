package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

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

// check calls Check of the gate, which holds the call until the result of the
// commit is there.
func (q *queue) check(ctx context.Context, commit string) (gateAnswer, error) {
	var a gateAnswer
	body, err := json.Marshal(map[string]string{"commit": commit})
	if err != nil {
		return a, err
	}
	url := q.cfg.Gate + "/Check"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab"+url, bytes.NewReader(body))
	if err != nil {
		return a, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := q.http.Do(req)
	if err != nil {
		return a, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, connectclient.MaxAnswer))
	if err != nil {
		return a, err
	}
	if resp.StatusCode != http.StatusOK {
		if e := connectclient.DecodeError(answer); e != nil {
			return a, e
		}
		return a, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return a, json.Unmarshal(answer, &a)
}
