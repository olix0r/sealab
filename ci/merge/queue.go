package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/service"
)

// What the queue keeps has these bounds.
const (
	maxAnswers = 200
	maxLine    = 64
	// maxBranch is the most bytes of the name of a branch.
	maxBranch = 255
)

// maxBroke is the number of times that the queue asks a gate that could not
// tell, or runs a git of its own that fails, before it ends the try.
const maxBroke = 3

// config is what the flags give, and the socket of the realm.
type config struct {
	Name, State, Remote, Gate, Main, Try, Socket string
}

// The steps of a try.
const (
	stepJoin = "join"
	stepGate = "gate"
	stepPush = "push"
)

// entry is a branch in the line. The first one is under way.
type entry struct {
	Branch      string `json:"branch"`
	Commit      string `json:"commit"`
	Message     string `json:"message,omitempty"`
	Author      string `json:"author,omitempty"`
	HostChecked bool   `json:"host_checked,omitempty"`
	// Repairs says that a call gave repairs_main.
	Repairs bool      `json:"repairs,omitempty"`
	Queued  time.Time `json:"queued"`
	Started time.Time `json:"started,omitzero"`
	Step    string    `json:"step,omitempty"`
	// Joined is the commit that the gate runs, and Base the tip of main that it
	// was joined with.
	Base   string `json:"base,omitempty"`
	Joined string `json:"joined,omitempty"`
	// Asked says that a call of Check for Joined went out, so that the gate
	// may have a run of it.
	Asked bool `json:"asked,omitempty"`
	// Passed says that the gate passed Joined and that nothing holds it for the
	// host, and Flaky with which tests.
	Passed bool     `json:"passed,omitempty"`
	Flaky  []string `json:"flaky,omitempty"`
	// Pushed says that a push of Joined to main may have landed.
	Pushed bool `json:"pushed,omitempty"`
	Broke  int  `json:"broke,omitempty"`
	// Trouble is the last thing that held the step.
	Trouble string `json:"trouble,omitempty"`
}

// record is an answer as the state keeps it.
type record struct {
	Answer
	// Joined is, for needs_host, the commit that the gate passed, and Made
	// what its message and author were made of.
	Joined string `json:"joined,omitempty"`
	Made   string `json:"made,omitempty"`
}

// made is the hash of what a caller gives for a merge commit.
func made(message, author string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(message+"\x00"+author)))
}

// state is what the file state.json holds.
type state struct {
	Line []*entry `json:"line"`
	// Answers has the oldest first.
	Answers []record `json:"answers"`
}

// call is a try that callers wait for.
type call struct {
	done chan struct{}
	a    Answer
	err  error
}

type queue struct {
	cfg    config
	logger *slog.Logger
	git    *mirror
	http   *http.Client
	// pause is the first wait before the queue tries again.
	pause time.Duration

	// wake holds one value when the line may have a new entry.
	wake chan struct{}

	// mu guards st, calls, cancel and each entry of the line, and holds each
	// write of the state beside the others.
	mu    sync.Mutex
	st    state
	calls map[string]*call
	// cancel ends the try of the first entry.
	cancel context.CancelFunc
}

// newQueue reads the state of the directory cfg.State.
func newQueue(cfg config, logger *slog.Logger) (*queue, error) {
	q := &queue{cfg: cfg, logger: logger, pause: time.Second, wake: make(chan struct{}, 1), calls: map[string]*call{},
		http: &http.Client{Transport: connectclient.New(cfg.Socket, "")}}
	if err := os.MkdirAll(cfg.State, 0o700); err != nil {
		return nil, err
	}
	var err error
	if q.git, err = newMirror(filepath.Join(cfg.State, "repo.git"), cfg.Remote); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(q.stateFile())
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, &q.st); err != nil {
			return nil, fmt.Errorf("the file %s does not parse: %v", q.stateFile(), err)
		}
	}
	for _, e := range q.st.Line {
		q.calls[e.Commit] = &call{done: make(chan struct{})}
	}
	return q, nil
}

func (q *queue) stateFile() string { return filepath.Join(q.cfg.State, "state.json") }

// save writes the state. The caller holds q.mu.
func (q *queue) save() error {
	data, err := json.Marshal(q.st)
	if err != nil {
		return err
	}
	return replace(q.stateFile(), data)
}

// replace puts data in place of the file at path, so that a reader and a
// crash find one file whole.
func replace(path string, data []byte) error {
	next := path + ".new"
	f, err := os.OpenFile(next, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := cmp.Or(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(next, path)
}

var (
	// Merge takes fullID alone: a branch can come to hold another commit with
	// the same first digits, which the caller never read. Drop lands nothing,
	// and takes commitID.
	fullID     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	commitID   = regexp.MustCompile(`^[0-9a-f]{4,40}$`)
	authorForm = regexp.MustCompile(`^[^<>\n\x00]*[\pL\pN][^<>\n\x00]* <[^<>\s\x00]+>$`)
)

// matches are the entries of the line whose commits start with id. The caller
// holds q.mu.
func (q *queue) matches(id string) []*entry {
	var all []*entry
	for _, e := range q.st.Line {
		if strings.HasPrefix(e.Commit, id) {
			all = append(all, e)
		}
	}
	return all
}

// share gives the call of the one entry of the line that in names, or nil. The
// caller holds q.mu.
func (q *queue) share(in mergeInput) *call {
	all := q.matches(in.Commit)
	if len(all) != 1 {
		return nil
	}
	changed := in.HostChecked && !all[0].HostChecked
	if changed {
		all[0].HostChecked = true
	}
	if in.RepairsMain && !all[0].Repairs {
		changed = true
		all[0].Repairs = true
		// The first of the line is where a repair goes.
		if i := slices.Index(q.st.Line, all[0]); i > 0 {
			q.st.Line = slices.Delete(q.st.Line, i, i+1)
			q.place(all[0])
		}
	}
	if changed {
		if err := q.save(); err != nil {
			q.logger.Error("the queue cannot write its state", slog.Any("error", err))
		}
	}
	return q.calls[all[0].Commit]
}

// merge answers for the commit of in, from the state or from a try.
func (q *queue) merge(ctx context.Context, in mergeInput) (Answer, error) {
	switch {
	case !fullID.MatchString(in.Commit):
		return Answer{}, service.Errorf(service.InvalidArgument, "commit is not a full id: give the full id, 40 of 0-9 and a-f")
	case in.Branch == "" || len(in.Branch) > maxBranch:
		return Answer{}, service.Errorf(service.InvalidArgument, "branch is not the name of a branch: 1 to %d bytes", maxBranch)
	case in.Author != "" && !authorForm.MatchString(in.Author):
		return Answer{}, service.Errorf(service.InvalidArgument, "author is not a name, a space and an address in angle brackets")
	}
	q.mu.Lock()
	c := q.share(in)
	q.mu.Unlock()
	if c == nil {
		var a Answer
		var err error
		if c, a, err = q.enter(ctx, in); c == nil {
			return a, err
		}
	}
	select {
	case <-c.done:
		return c.a, c.err
	case <-ctx.Done():
	case <-service.Stopping(ctx):
	}
	return Answer{}, service.Errorf(service.Unavailable, "the call ends before the try of %s, which goes on: ask again", in.Commit)
}

// enter puts the commit of in at the end of the line, or gives the call of its
// try, or gives no call and the answer that there is.
func (q *queue) enter(ctx context.Context, in mergeInput) (*call, Answer, error) {
	full, main, err := q.look(ctx, in.Commit)
	if err != nil {
		return nil, Answer{}, err
	}
	held, err := q.git.holds(ctx, main, full)
	if err != nil {
		return nil, Answer{}, err
	}
	forward, err := q.git.holds(ctx, full, main)
	if err != nil {
		return nil, Answer{}, err
	}
	in.Commit = full

	q.mu.Lock()
	defer q.mu.Unlock()
	if c := q.share(in); c != nil {
		return c, Answer{}, nil
	}
	// passed is the needs_host whose joined commit this try lands.
	var passed *record
	for _, a := range slices.Backward(q.st.Answers) {
		if a.Commit != full {
			continue
		}
		// A needs_host with no joined commit is no word of a gate.
		if a.Main != main || a.Result == needsHost && a.Joined == "" {
			break
		}
		if a.Result != needsHost || !in.HostChecked {
			return nil, a.Answer, nil
		}
		// A commit that lands as it is has no message of a caller.
		if a.Joined == full || a.Made == made(in.Message, in.Author) {
			passed = &a
		}
		break
	}
	if held {
		a := Answer{Branch: in.Branch, Commit: full, Result: merged, Main: main}
		q.keep(record{Answer: a})
		if err := q.save(); err != nil {
			q.logger.Error("the queue cannot write its state", slog.Any("error", err))
		}
		return nil, a, nil
	}
	if !forward && strings.TrimSpace(in.Message) == "" {
		return nil, Answer{}, noMessage(full)
	}
	// A main that fails can fill the line, and the repair must still come in:
	// the repairs have a bound of their own.
	waiting := len(q.st.Line)
	if in.RepairsMain {
		waiting = 0
		for _, e := range q.st.Line {
			if e.Repairs {
				waiting++
			}
		}
	}
	if waiting >= maxLine {
		return nil, Answer{}, service.Errorf(service.Unavailable, "the line is full: %d branches", maxLine)
	}
	e := &entry{Branch: in.Branch, Commit: full, Message: in.Message, Author: in.Author,
		HostChecked: in.HostChecked, Repairs: in.RepairsMain, Queued: time.Now().UTC()}
	if passed != nil {
		e.Base, e.Joined, e.Passed, e.Flaky = passed.Main, passed.Joined, true, passed.Flaky
	}
	q.place(e)
	if err := q.save(); err != nil {
		q.st.Line = slices.DeleteFunc(q.st.Line, func(x *entry) bool { return x == e })
		return nil, Answer{}, service.Errorf(service.Unavailable, "the queue cannot write its state: %v", err)
	}
	c := &call{done: make(chan struct{})}
	q.calls[full] = c
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return c, Answer{}, nil
}

// place puts e in the line: at the end, and a repair before each branch that
// is none. It goes behind a first branch whose push may have landed, and else
// before the try under way, which ends and starts again at its turn. The caller
// holds q.mu.
func (q *queue) place(e *entry) {
	i := len(q.st.Line)
	if e.Repairs {
		for i = 0; i < len(q.st.Line) && (q.st.Line[i].Repairs || i == 0 && q.st.Line[i].Pushed); i++ {
		}
		if i == 0 && q.cancel != nil {
			q.cancel()
		}
	}
	q.st.Line = slices.Insert(q.st.Line, i, e)
}

// blocked starts the trouble of a branch that a main that fails holds.
const blocked = "the gate says that main fails at "

// holdBack says why the queue lands nothing of e now, or nil. A gate that
// cannot say holds nothing, and neither does a queue of another branch than
// main, which is the one that the gate tells of.
func (q *queue) holdBack(ctx context.Context, e *entry) error {
	q.mu.Lock()
	repairs := e.Repairs
	q.mu.Unlock()
	if repairs || q.cfg.Main != "main" {
		return nil
	}
	run := q.mainFailed(ctx)
	if run == nil {
		return nil
	}
	var tests []string
	for _, f := range run.Failures {
		tests = append(tests, strings.TrimSpace(f.Package+" "+f.Test))
	}
	return fmt.Errorf("%s%s, so the queue lands only a call with repairs_main: %s", blocked, run.Commit, strings.Join(tests, ", "))
}

func noMessage(commit string) error {
	return service.Errorf(service.InvalidArgument, "%s does not hold the tip of main, so it needs a merge commit: give message", commit)
}

// look fetches the remote, and gives the full id of the commit that id names
// and the tip of main.
func (q *queue) look(ctx context.Context, id string) (full, main string, err error) {
	if err := q.git.fetch(ctx); err != nil {
		return "", "", service.Errorf(service.Unavailable, "the queue cannot fetch: %v", err)
	}
	full, err = q.git.resolve(ctx, id)
	if err != nil {
		return "", "", service.Errorf(service.NotFound, "no commit %s on a branch of the remote", id)
	}
	on, err := q.git.onBranch(ctx, full)
	if err != nil {
		return "", "", err
	}
	if !on {
		return "", "", service.Errorf(service.NotFound, "no commit %s on a branch of the remote", id)
	}
	if main, err = q.git.resolve(ctx, "refs/heads/"+q.cfg.Main); err != nil {
		return "", "", service.Errorf(service.Unavailable, "the remote has no branch %s", q.cfg.Main)
	}
	return full, main, nil
}

// work tries the branches of the line, one at a time, until ctx ends.
func (q *queue) work(ctx context.Context) {
	for ctx.Err() == nil {
		q.mu.Lock()
		if len(q.st.Line) == 0 {
			q.mu.Unlock()
			select {
			case <-q.wake:
			case <-ctx.Done():
			}
			continue
		}
		e := q.st.Line[0]
		tctx, cancel := context.WithCancel(ctx)
		q.cancel = cancel
		q.mu.Unlock()
		if e.Started.IsZero() {
			q.set(e, func() { e.Started = time.Now().UTC() })
		}
		q.try(tctx, e)
		cancel()
	}
}

// set changes e and writes the state. The worker alone calls it, and it reads
// without q.mu the members that only it changes.
func (q *queue) set(e *entry, change func()) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	change()
	err := q.save()
	if err != nil {
		q.logger.Error("the queue cannot write its state", slog.Any("error", err))
	}
	return err
}

func (q *queue) step(e *entry, step string) {
	q.set(e, func() {
		if e.Step != step {
			e.Step, e.Trouble = step, ""
		}
	})
}

// errMoved says that main moved, so that the try starts again.
var errMoved = errors.New("main moved")

// fault is an error that counts toward maxBroke. An error that is not one says
// that the gate or the remote is away, and the queue waits for it.
type fault struct{ error }

// ending is an error that ends the try at once.
type ending struct{ error }

// try runs attempts of e until one has an answer or ctx ends.
func (q *queue) try(ctx context.Context, e *entry) {
	pause := q.pause
	for ctx.Err() == nil {
		a, err := q.attempt(ctx, e)
		if ctx.Err() != nil {
			return
		}
		var broke fault
		var end ending
		switch {
		case a != nil:
			q.finish(e, a, nil)
			return
		case errors.Is(err, errMoved):
			pause = q.pause
			continue
		case errors.As(err, &end):
			q.finish(e, nil, end.error)
			return
		case errors.As(err, &broke):
			q.set(e, func() { e.Broke++ })
			if e.Broke >= maxBroke {
				q.finish(e, nil, service.Errorf(service.Unavailable, "no result for %s, in %d tries: %v", e.Commit, e.Broke, err))
				return
			}
		}
		q.logger.Warn("the try waits", slog.String("commit", e.Commit), slog.String("step", e.Step), slog.Any("error", err))
		q.set(e, func() { e.Trouble = err.Error() })
		select {
		case <-time.After(pause):
		case <-ctx.Done():
		}
		pause = min(2*pause, time.Minute)
	}
}

// attempt takes e from where its state says as far as it can. It gives the
// answer, or what holds it.
func (q *queue) attempt(ctx context.Context, e *entry) (*Answer, error) {
	if err := q.git.fetch(ctx); err != nil {
		return nil, err
	}
	main, err := q.git.resolve(ctx, "refs/heads/"+q.cfg.Main)
	if err != nil {
		return nil, fmt.Errorf("the remote has no branch %s", q.cfg.Main)
	}
	// A main that holds the commit that the gate passed, or the branch, needs
	// no push.
	if e.Passed {
		if ok, err := q.git.holds(ctx, main, e.Joined); err != nil {
			return nil, fault{err}
		} else if ok {
			return q.landed(e, e.Joined), nil
		}
	}
	if ok, err := q.git.holds(ctx, main, e.Commit); err != nil {
		return nil, fault{err}
	} else if ok {
		return q.landed(e, main), nil
	}
	if e.Pushed {
		q.set(e, func() { e.Pushed = false })
	}
	// A gate run on a main that fails would tell little.
	if err := q.holdBack(ctx, e); err != nil {
		return nil, err
	}
	if strings.HasPrefix(e.Trouble, blocked) {
		q.set(e, func() { e.Trouble = "" })
	}
	if _, err := q.git.resolve(ctx, e.Joined); e.Base != main || err != nil {
		if a, err := q.join(ctx, e, main); a != nil || err != nil {
			return a, err
		}
	}
	if !e.Passed {
		if a, err := q.ask(ctx, e); a != nil || err != nil {
			return a, err
		}
	}
	return q.move(ctx, e)
}

func (q *queue) landed(e *entry, main string) *Answer {
	return &Answer{Result: merged, Main: main, Flaky: e.Flaky}
}

// join makes the commit that lands when the gate passes it: the commit of e
// when it holds main, and else a merge commit. An answer says why there is
// none.
func (q *queue) join(ctx context.Context, e *entry, main string) (*Answer, error) {
	q.step(e, stepJoin)
	bases, err := q.git.bases(ctx, main, e.Commit)
	if err != nil {
		return nil, fault{err}
	}
	if len(bases) == 0 {
		return &Answer{Result: conflict, Main: main}, nil
	}
	joined := e.Commit
	if forward, err := q.git.holds(ctx, e.Commit, main); err != nil {
		return nil, fault{err}
	} else if !forward {
		tree, clean, files, named, err := q.git.join(ctx, main, e.Commit)
		if err != nil {
			return nil, fault{err}
		}
		elsewhere := slices.ContainsFunc(named, func(f string) bool { return f != changesFile })
		if slices.Equal(files, []string{changesFile}) && !elsewhere && len(bases) == 1 {
			both, ok, err := q.git.joinChanges(ctx, tree, bases[0], main, e.Commit)
			if err != nil {
				return nil, fault{err}
			}
			if ok {
				tree, clean = both, true
			}
		}
		if !clean {
			return &Answer{Result: conflict, Main: main, Files: files}, nil
		}
		if strings.TrimSpace(e.Message) == "" {
			return nil, ending{noMessage(e.Commit)}
		}
		if joined, err = q.git.commit(ctx, tree, main, e.Commit, e.Message, e.Author); err != nil {
			return nil, fault{err}
		}
	}
	return nil, q.set(e, func() { e.Base, e.Joined, e.Asked, e.Passed, e.Flaky = main, joined, false, false, nil })
}

// ask puts the joined commit on the working branch and asks the gate for its
// result. A commit that passed, and that nothing holds for the host, has no
// answer yet.
func (q *queue) ask(ctx context.Context, e *entry) (*Answer, error) {
	q.step(e, stepGate)
	if err := q.git.push(ctx, e.Joined, q.cfg.Try, true); err != nil {
		return nil, err
	}
	q.set(e, func() { e.Asked = true })
	res, err := q.check(ctx, e.Joined)
	var said *service.Error
	switch {
	case errors.As(err, &said) && said.Code == service.Unavailable && strings.HasPrefix(said.Message, fmt.Sprintf(brokeForm, e.Joined)):
		return nil, fault{err}
	case err != nil:
		return nil, err
	case res.Commit == e.Joined && res.Result == "failed":
		return &Answer{Result: failed, Main: e.Base, Failures: res.Failures}, nil
	case res.Commit != e.Joined || res.Result != "passed":
		return nil, fault{fmt.Errorf("the gate answers %q for %q, not a result for %s", res.Result, res.Commit, e.Joined)}
	}
	var flaky []string
	for _, f := range res.Flaky {
		flaky = append(flaky, f.Package+" "+f.Test)
	}
	q.mu.Lock()
	checked := e.HostChecked
	q.mu.Unlock()
	if !checked {
		held := &Answer{Result: needsHost, Main: e.Base, Flaky: flaky}
		// A list that the queue cannot read is not an empty one.
		switch {
		case res.Covers == nil || res.Covers.Host == nil:
			held.Why = noHost
			return held, nil
		case len(res.Covers.Host) > 0:
			held.HostChecks = res.Covers.Host
			return held, nil
		}
	}
	return nil, q.set(e, func() { e.Passed, e.Flaky = true, flaky })
}

// noHost is why a passed commit needs the host when the gate says nothing of
// it.
const noHost = "the result of the gate has no covers.host, as from an older gate, so the queue cannot tell what stays for the host"

// move pushes the commit that the gate passed to main. main only goes forward:
// the push has no force, so it lands only while the commit holds the tip that
// the remote has. A main that somebody rewound holds less than the commit, and
// the push would put back what the rewind took out, so the queue looks at main
// again first.
func (q *queue) move(ctx context.Context, e *entry) (*Answer, error) {
	if ok, err := q.git.holds(ctx, e.Joined, e.Base); err != nil || !ok {
		return nil, fault{cmp.Or(err, fmt.Errorf("%s does not hold %s", e.Joined, e.Base))}
	}
	if main, err := q.tip(ctx); err != nil {
		return nil, err
	} else if main != e.Base {
		return nil, errMoved
	}
	// main can have failed during the run.
	if err := q.holdBack(ctx, e); err != nil {
		return nil, err
	}
	q.step(e, stepPush)
	q.mu.Lock()
	// A Drop that came first has ended the try.
	err := ctx.Err()
	if err == nil {
		e.Pushed = true
		err = q.save()
	}
	q.mu.Unlock()
	if err != nil {
		return nil, err
	}
	perr := q.git.push(ctx, e.Joined, q.cfg.Main, false)
	if perr == nil {
		return q.landed(e, e.Joined), nil
	}
	// The push can have landed although git says that it failed. A remote
	// that does not answer fails the fetch too, and the queue waits for it.
	// One that answers says by its tip whether main moved.
	main, err := q.tip(ctx)
	if err != nil {
		return nil, err
	}
	if ok, err := q.git.holds(ctx, main, e.Joined); err != nil {
		return nil, err
	} else if ok {
		return q.landed(e, e.Joined), nil
	}
	q.set(e, func() { e.Pushed = false })
	if main != e.Base {
		return nil, errMoved
	}
	return nil, perr
}

// tip fetches the remote, and gives the tip of main.
func (q *queue) tip(ctx context.Context) (string, error) {
	if err := q.git.fetch(ctx); err != nil {
		return "", err
	}
	return q.git.resolve(ctx, "refs/heads/"+q.cfg.Main)
}

// keep adds a to the answers. The caller holds q.mu.
func (q *queue) keep(a record) {
	q.st.Answers = append(q.st.Answers, a)
	q.st.Answers = q.st.Answers[max(len(q.st.Answers)-maxAnswers, 0):]
}

// finish takes e out of the line, keeps its answer, and answers its callers. A
// try with an error has no answer. It does nothing for an entry that is out of
// the line.
func (q *queue) finish(e *entry, a *Answer, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.remove(e, a, err)
}

// remove is finish for a caller that holds q.mu.
func (q *queue) remove(e *entry, a *Answer, err error) {
	i := slices.Index(q.st.Line, e)
	if i < 0 {
		return
	}
	q.st.Line = slices.Delete(q.st.Line, i, i+1)
	var kept Answer
	if a != nil {
		a.Branch, a.Commit = e.Branch, e.Commit
		a.Waited = seconds(e.Queued, cmp.Or(e.Started, time.Now()))
		if !e.Started.IsZero() {
			a.Seconds = seconds(e.Started, time.Now())
		}
		r := record{Answer: *a}
		if a.Result == needsHost {
			r.Joined, r.Made = e.Joined, made(e.Message, e.Author)
		}
		q.keep(r)
		kept = *a
		q.logger.Info("the try ends", slog.String("commit", e.Commit), slog.String("result", a.Result))
	}
	if serr := q.save(); serr != nil {
		q.logger.Error("the queue cannot write its state", slog.Any("error", serr))
	}
	if c := q.calls[e.Commit]; c != nil {
		c.a, c.err = kept, err
		delete(q.calls, e.Commit)
		close(c.done)
	}
}

func seconds(from, to time.Time) int { return int(to.Sub(from).Seconds()) }

// drop takes a branch out of the line.
func (q *queue) drop(ctx context.Context, in commitInput) (dropOutput, error) {
	if !commitID.MatchString(in.Commit) {
		return dropOutput{}, service.Errorf(service.InvalidArgument, "commit is not an id: 4 to 40 of 0-9 and a-f")
	}
	// The tip of the copy is where the answer leaves main.
	main, _ := q.git.resolve(ctx, "refs/heads/"+q.cfg.Main)
	q.mu.Lock()
	defer q.mu.Unlock()
	all := q.matches(in.Commit)
	switch {
	case len(all) == 0:
		return dropOutput{}, service.Errorf(service.NotFound, "no commit %s in the line", in.Commit)
	case len(all) > 1:
		return dropOutput{}, service.Errorf(service.InvalidArgument, "the id %s names more than one commit: give more of it", in.Commit)
	case all[0].Pushed:
		return dropOutput{}, service.Errorf(service.Unavailable, "the push of %s is under way, so it may land: ask again", q.cfg.Main)
	}
	e := all[0]
	out := dropOutput{Branch: e.Branch, Commit: e.Commit}
	if e == q.st.Line[0] && e.Step == stepGate && e.Asked && !e.Passed {
		out.Note = "the queue cannot end the run of the gate, which goes on for " + e.Joined
	}
	if e == q.st.Line[0] && q.cancel != nil {
		q.cancel()
	}
	q.remove(e, &Answer{Result: dropped, Main: main}, nil)
	return out, nil
}
