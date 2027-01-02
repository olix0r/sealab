package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/itemservice"
	"tangled.org/olix0r.net/sealab/service"
)

// itemKey is the key of the gate's item of the flaky tests, and mainKey that
// of the item of a main that fails. maxWhat bounds the text of one below the
// bound of a list. slowKey is the key of the item of the short runs over budget,
// maxSlowest the most parts that a result names, and maxPartName the most bytes
// of the name of one.
const (
	itemKey = "flaky-tests"
	mainKey = "main-fails"
	maxWhat = 4000

	slowKey     = "slow-runs"
	maxSlowest  = 5
	maxPartName = 100
)

// whatFlaked is the text of the item: the tests that flaked in the last 7
// days, the worst first, or "" when there are none.
func (g *gate) whatFlaked() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	type count struct {
		name  testName
		times int
	}
	var all []count
	for _, k := range g.st.Flakes {
		n := 0
		for _, at := range k.At {
			if time.Since(at) <= recent {
				n++
			}
		}
		if n > 0 {
			all = append(all, count{k.testName, n})
		}
	}
	if len(all) == 0 {
		return ""
	}
	slices.SortFunc(all, func(a, b count) int {
		return cmp.Or(b.times-a.times, strings.Compare(a.name.Package+" "+a.name.Test, b.name.Package+" "+b.name.Test))
	})
	what := "Flaky tests of the last 7 days, the worst first:"
	for i, c := range all {
		line := fmt.Sprintf("\n%s %s: %d", c.name.Package, c.name.Test, c.times)
		if len(what)+len(line) > maxWhat {
			return what + fmt.Sprintf("\nand %d more", len(all)-i)
		}
		what += line
	}
	return what
}

// budget is the most time that a run of a part should take, so that most
// changes land in under 5 minutes.
const budget = 5 * time.Minute

// whatSlow is the text of the item of the runs of a part over budget in the
// last 7 days, or "" when there are none. It groups them by the part that took
// longest, the one of most runs first.
func (g *gate) whatSlow() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	type group struct {
		part string
		runs int
		// worst is the longest run.
		worst shortRun
	}
	var all []*group
	runs, over := 0, 0
	for _, r := range g.st.Short {
		if time.Since(r.At) > recent {
			continue
		}
		runs++
		if r.Seconds <= int(budget.Seconds()) {
			continue
		}
		over++
		i := slices.IndexFunc(all, func(x *group) bool { return x.part == r.Slowest.Name })
		if i < 0 {
			i = len(all)
			all = append(all, &group{part: r.Slowest.Name})
		}
		all[i].runs++
		if r.Seconds > all[i].worst.Seconds {
			all[i].worst = r
		}
	}
	if over == 0 {
		return ""
	}
	slices.SortFunc(all, func(a, b *group) int {
		return cmp.Or(b.runs-a.runs, b.worst.Seconds-a.worst.Seconds, strings.Compare(a.part, b.part))
	})
	what := fmt.Sprintf("In the last 7 days, %d of %d runs of a part took over %d s. By the part that took longest:", over, runs, int(budget.Seconds()))
	for i, x := range all {
		line := fmt.Sprintf("\n%s: %d, the longest %d s at %s, with %d s in that part", cmp.Or(x.part, "unknown"), x.runs, x.worst.Seconds, x.worst.Commit, x.worst.Slowest.Seconds)
		if len(what)+len(line) > maxWhat {
			return what + fmt.Sprintf("\nand %d more", len(all)-i)
		}
		what += line
	}
	return what
}

// leftOut says whether a run that covered c left out the test.
func leftOut(c Covers, t testName) bool {
	if patterns, ok := c.Only[t.Package]; ok && t.Test != "" {
		return !slices.ContainsFunc(patterns, func(p string) bool { return regexp.MustCompile(p).MatchString(t.Test) })
	}
	return slices.Contains(c.LeftOut, t.Package)
}

// whatFails is the text of the item of main: each test that failed in the
// whole run of res, and how many of the runs since the last whole one had left
// it out.
func whatFails(res Result, since []Covers) string {
	what := "main fails at " + res.Commit + ":"
	for i, f := range res.Failures {
		line := "\n" + strings.TrimSpace(f.Package+" "+f.Test)
		if f.Package != "" {
			n := 0
			for _, c := range since {
				if leftOut(c, testName{f.Package, f.Test}) {
					n++
				}
			}
			line += fmt.Sprintf(": left out by %d of %d runs since the last whole run", n, len(since))
		}
		if len(what)+len(line) > maxWhat {
			return what + fmt.Sprintf("\nand %d more", len(res.Failures)-i)
		}
		what += line
	}
	return what
}

// fileItem files the item of the flaky tests, or closes it when no test
// flaked.
func (g *gate) fileItem(ctx context.Context) { g.file(ctx, itemKey, g.whatFlaked()) }

// fileSlow files the item of the short runs over budget, or closes it when
// there are none.
func (g *gate) fileSlow(ctx context.Context) { g.file(ctx, slowKey, g.whatSlow()) }

// fileMain files the item of a main that fails, or closes it when the whole
// run of main passed.
func (g *gate) fileMain(ctx context.Context, res Result, since []Covers) {
	what := ""
	if res.Result == failed {
		what = whatFails(res, since)
	}
	g.file(ctx, mainKey, what)
}

// listOfTheJob is the path of the list that the gate files in when its realm
// holds a list there (docs/realm-contract.md, "The names of services").
const listOfTheJob = "/s/items"

// file files the item key in the list of items that the realm holds, or closes
// it when what is "": the list at listOfTheJob, else the first that the realm
// lists with the protocol of one. A realm with no list, or a list that does not
// answer, breaks nothing.
func (g *gate) file(ctx context.Context, key, what string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	answer, err := g.tasks.post(ctx, "/sys/service/List", struct{}{})
	var list struct {
		Services []struct{ Service, Protocol string }
	}
	if err == nil {
		err = json.Unmarshal(answer, &list)
	}
	if err != nil {
		g.logger.Warn("no item: the gate cannot list its services", slog.Any("error", err))
		return
	}
	at := ""
	for _, s := range list.Services {
		if s.Protocol == itemservice.Protocol && (at == "" || s.Service == listOfTheJob) {
			at = s.Service
		}
	}
	if at == "" {
		return
	}
	if what != "" {
		_, err = g.tasks.post(ctx, at+"/File", map[string]string{"key": key, "for": "sealab", "what": what})
	} else if _, err = g.tasks.post(ctx, at+"/Close", map[string]string{"key": key}); isCode(err, service.NotFound) {
		err = nil
	}
	if err != nil {
		g.logger.Warn("no item: the list does not take it", slog.String("list", at), slog.Any("error", err))
	}
}
