package main

import (
	"context"
	"log/slog"
	"slices"
	"time"
)

// testedMain is the newest commit of main that passed a whole run.
type testedMain struct {
	Commit string    `json:"commit" jsonschema:"The full id of the commit."`
	At     time.Time `json:"at" jsonschema:"When the gate knew it: the end of its run, or, for a commit that passed before it was on main, the look that found it there."`
}

// mainRun is the newest whole run of main. With no failure it passed.
type mainRun struct {
	Commit   string       `json:"commit" jsonschema:"The full id of the commit."`
	At       time.Time    `json:"at" jsonschema:"When the gate knew it."`
	Failures []failedTest `json:"failures" jsonschema:"The first 50 tests that failed, each with the package and the test that the result gives."`
}

type failedTest struct {
	Package string `json:"package" jsonschema:"The package of the failure, as the result gives it."`
	Test    string `json:"test" jsonschema:"The test of the failure, as the result gives it."`
}

// wholeResult says whether the result is of the whole suite, with the Nix checks.
func wholeResult(r Result) bool { return answers(r, false, true) }

// note keeps what the result says of main, when its commit is on the main of the
// copy now. A pass counts for each commit of main, and a failure
// only when tip says that the run was one of the tip: an old commit that fails
// says nothing of main now. A run of an older commit than the one that the gate
// keeps changes nothing.
func (g *gate) note(ctx context.Context, r Result, tip bool) {
	if !wholeResult(r) || r.Result != passed && !tip {
		return
	}
	g.noting.Lock()
	defer g.noting.Unlock()
	g.mu.Lock()
	tested, newest := g.st.Tested, g.st.MainRun
	g.mu.Unlock()
	holds := func(rev, commit string) bool {
		ok, err := g.git.holds(ctx, rev, commit)
		if err != nil {
			g.logger.Warn("the gate cannot tell the history of main", slog.String("commit", commit), slog.Any("error", err))
		}
		return ok
	}
	// Not main at the start of the run: a run that took long must not take a
	// newer record for one that main lost.
	main, err := g.git.resolve(ctx, "refs/heads/main")
	if err != nil || !holds(main, r.Commit) {
		return
	}
	// A commit that main no longer has, as after a rewind, gives way.
	newer := func(old string) bool { return holds(r.Commit, old) || !holds(main, old) }
	isTested := r.Result == passed && (tested == nil || newer(tested.Commit))
	isNewest := newest == nil || newer(newest.Commit)
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now().UTC()
	if isTested {
		g.st.Tested = &testedMain{r.Commit, now}
	}
	if isNewest {
		run := &mainRun{Commit: r.Commit, At: now, Failures: []failedTest{}}
		for _, f := range r.Failures {
			// An entry that names neither only speaks of the others.
			if len(run.Failures) == maxFailures || f.Package == "" && f.Test == "" {
				continue
			}
			run.Failures = append(run.Failures, failedTest{f.Package, f.Test})
		}
		g.st.MainRun = run
	}
	if err := g.save(); err != nil {
		g.logger.Error("the gate cannot write its state", slog.Any("error", err))
	}
}

// retryMain is how long the gate waits before it runs a tip again whose run
// gave no result.
const retryMain = 10 * time.Minute

// next puts the next run of the second lane in its line, which is empty, and
// says whether it did: the run of the day with -race, or, after a merge, the run
// of a tip of main with no whole result.
func (l *lane) next(ctx context.Context) bool {
	return l.daily(ctx) || l.merged(ctx)
}

// daily puts main in the second line, to run whole and with -race, when the
// last such run is a day old and main has moved since.
func (l *lane) daily(ctx context.Context) bool {
	l.mu.Lock()
	last, tried := l.st.Whole, l.st.Tried
	// A gate with one line can have left such a run in that of the calls.
	under := slices.ContainsFunc(l.st.Queue, func(e entry) bool { return e.Daily })
	l.mu.Unlock()
	if under || l.cfg.Daily == 0 || time.Since(last.At) < l.cfg.Daily || time.Since(tried) < l.cfg.Daily {
		return false
	}
	main, ok := l.tip(ctx)
	if !ok || main == last.Commit {
		return false
	}
	return l.enter(entry{Commit: main, Full: true, Daily: true, Own: true}, func() { l.st.Tried = time.Now().UTC() })
}

// merged looks at main after merges. A tip with a whole result is noted, and one
// with none gets a run.
func (l *lane) merged(ctx context.Context) bool {
	if !l.cfg.AfterMerge {
		return false
	}
	main, ok := l.tip(ctx)
	if !ok {
		return false
	}
	l.mu.Lock()
	newest, asked := l.st.MainRun, l.st.Asked
	r, has := l.result(main)
	// A whole run of the tip that a call asked for gives the result.
	under := slices.ContainsFunc(l.st.Queue, func(e entry) bool {
		return e.Commit == main && (e.Full || e.Choice != nil && e.Choice.Whole && e.Choice.NoNix == "")
	})
	l.mu.Unlock()
	switch {
	case newest != nil && newest.Commit == main || under:
		return false
	case has && wholeResult(r):
		l.note(ctx, r, true)
		return false
	case asked != nil && asked.Commit == main && time.Since(asked.At) < retryMain:
		return false
	}
	return l.enter(entry{Commit: main, Full: true, Own: true}, func() { l.st.Asked = &askedMain{main, time.Now().UTC()} })
}

// askedMain is the tip for which the gate last started a run after a merge.
type askedMain struct {
	Commit string    `json:"commit"`
	At     time.Time `json:"at"`
}

// tip fetches the remote, and gives the tip of main.
func (l *lane) tip(ctx context.Context) (string, bool) {
	if err := l.git.fetch(ctx); err != nil {
		l.logger.Warn("the gate cannot fetch", slog.Any("error", err))
		return "", false
	}
	main, err := l.git.resolve(ctx, "refs/heads/main")
	return main, err == nil
}

// enter puts e in the second line, which is empty, and does also in the same
// write of the state.
func (l *lane) enter(e entry, also func()) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.st.Main) > 0 {
		return false
	}
	l.st.Main = []entry{e}
	also()
	l.calls[e.key()] = &call{done: make(chan struct{})}
	if err := l.save(); err != nil {
		l.logger.Error("the gate cannot write its state", slog.Any("error", err))
	}
	return true
}
