package main

import (
	"context"
	"slices"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// lastAnswers is the most answers that List gives.
const lastAnswers = 20

type mergeInput struct {
	Branch      string `json:"branch" jsonschema:"The name of the branch, for the answer and List."`
	Commit      string `json:"commit" jsonschema:"The full id of the finished commit: 40 of 0-9 and a-f."`
	Message     string `json:"message,omitempty" jsonschema:"The message of the merge commit. Needed when the commit does not hold the tip of main."`
	Author      string `json:"author,omitempty" jsonschema:"The author of the merge commit: a name, a space and an address in angle brackets. Else that of the commit."`
	HostChecked bool   `json:"host_checked,omitempty" jsonschema:"The caller has checked on a host what the gate leaves to a check there."`
	RepairsMain bool   `json:"repairs_main,omitempty" jsonschema:"The commit repairs or undoes the fault of a main that fails: it goes first in the line, and lands although main fails."`
}

type commitInput struct {
	Commit string `json:"commit" jsonschema:"The id of the commit, full or short."`
}

type none struct{}

type place struct {
	Branch  string `json:"branch" jsonschema:"The branch that the caller named."`
	Commit  string `json:"commit" jsonschema:"The full id of its commit."`
	Step    string `json:"step,omitempty" jsonschema:"join, gate or push, for the try under way."`
	Joined  string `json:"joined,omitempty" jsonschema:"The commit that the gate runs."`
	Trouble string `json:"trouble,omitempty" jsonschema:"The last thing that held the step, as a gate or a remote that is away."`
	Waited  int    `json:"waited" jsonschema:"The time in the line, in seconds."`
}

type listOutput struct {
	UnderWay *place   `json:"under_way,omitempty" jsonschema:"The try that is under way."`
	Waiting  []place  `json:"waiting" jsonschema:"The branches that wait, in the order in which they are tried."`
	Answers  []Answer `json:"answers" jsonschema:"The last answers, the newest first."`
}

type dropOutput struct {
	Branch string `json:"branch" jsonschema:"The branch that left the line."`
	Commit string `json:"commit" jsonschema:"The full id of its commit."`
	Note   string `json:"note,omitempty" jsonschema:"Says that the run of the gate goes on, when one was under way."`
}

func (q *queue) list(context.Context, none) (listOutput, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := listOutput{Waiting: []place{}, Answers: []Answer{}}
	for i, e := range q.st.Line {
		p := place{Branch: e.Branch, Commit: e.Commit, Waited: seconds(e.Queued, time.Now())}
		if i == 0 {
			p.Step, p.Joined, p.Trouble = e.Step, e.Joined, e.Trouble
			if !e.Started.IsZero() {
				p.Waited = seconds(e.Queued, e.Started)
			}
			out.UnderWay = &p
			continue
		}
		out.Waiting = append(out.Waiting, p)
	}
	for _, a := range slices.Backward(q.st.Answers) {
		if len(out.Answers) == lastAnswers {
			break
		}
		out.Answers = append(out.Answers, a.Answer)
	}
	return out, nil
}

// services returns the service, for service.Handler.
func (q *queue) services() []service.Service {
	const commit = "3f9c2a1b7d4e5f60718293a4b5c6d7e8f9012345"
	const main = "8b1d0e6f2a3c4d5e6f708192a3b4c5d6e7f80912"
	const answer = `{"branch":"dev/x","commit":"` + commit + `","result":"merged","main":"` + main + `","waited":0,"seconds":1100}`
	return []service.Service{{
		Name: q.cfg.Name,
		Description: "Brings finished branches to " + q.cfg.Main + ": it joins a branch with the latest " + q.cfg.Main + ", asks the gate " + q.cfg.Gate +
			" for the result of the joined commit, and pushes that commit when the gate passes and no check stays for a host. It tries one branch at a time, first come, first served. " +
			"While the newest whole run of main failed, it lands only a call with repairs_main, which goes first. " +
			"A caller of this name can move " + q.cfg.Main + ".",
		Endpoints: []service.Endpoint{
			{
				Name: "Merge",
				Description: "Brings the commit, which is on a branch of the remote, to " + q.cfg.Main + ". It joins the line, and holds the call until there is an answer, with no bound of time. " +
					"commit is its full id: a branch can come to hold another commit with the same first digits, which the caller never read. " +
					"While main_failed of List of the gate is there, the branch keeps its place in the line and nothing lands, and trouble of List says why. A call with repairs_main, for the change that repairs or undoes the fault, goes first in the line and lands as before. " +
					"The end of the call ends no try: ask again with the same commit, which joins the try or gets the kept answer while " + q.cfg.Main + " is where that answer left it. " +
					"result is merged, failed (the gate failed: failures), conflict (git cannot join: files, when git names any), needs_host (the gate passed the joined commit: host_checks has what it leaves to a check on a host, or why says that its result does not tell; check there, and ask again with host_checked), or dropped. " +
					"After needs_host, a call with host_checked pushes the commit that the gate passed, with no new run, while " + q.cfg.Main + " is where that answer left it and, for a merge commit, message and author are the same. Else the queue tries the commit anew. " +
					"A commit that holds the tip of " + q.cfg.Main + " lands as it is. Else a merge commit with message lands. When git finds a conflict in CHANGES.md alone, the entries that the branch adds go above those of " + q.cfg.Main + ". " +
					"invalid_argument: an input has no valid form, as a commit that is not a full id, or a merge commit is needed and message is empty. " +
					"not_found: no branch of the remote has the commit. " +
					"unavailable: the line is full, which for repairs_main means that 64 repairs are in it, the call ended first, the remote cannot be read, or the queue has no result, as when the gate could not tell; then the branch left the line.",
				Examples: []service.Example{{Input: `{"branch":"dev/x","commit":"` + commit + `","message":"x: a part"}`, Output: answer}},
				Call:     service.Typed(q.merge),
			},
			{
				Name:        "List",
				Description: "Gives the try that is under way and its step, the branches that wait, in order, and the last answers.",
				Examples: []service.Example{{Input: `{}`, Output: `{"under_way":{"branch":"dev/y","commit":"` + commit + `","step":"gate","joined":"` + main + `","waited":30},` +
					`"waiting":[],"answers":[` + answer + `]}`}},
				Call: service.Typed(q.list),
			},
			{
				Name: "Drop",
				Description: "Takes the branch of a commit out of the line, or ends its try. Its callers get the answer dropped. It cannot end the run of the gate, and note says so when one goes on. " +
					"not_found: the line has no such commit. invalid_argument: commit is not an id, or it names more than one. unavailable: the push of " + q.cfg.Main + " is under way, so the commit may land.",
				Examples: []service.Example{{Input: `{"commit":"3f9c2a1b"}`, Output: `{"branch":"dev/x","commit":"` + commit + `","note":"the queue cannot end the run of the gate, which goes on for ` + main + `"}`}},
				Call:     service.Typed(q.drop),
			},
		},
	}}
}
