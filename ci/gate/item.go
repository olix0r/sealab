package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/itemservice"
	"tangled.org/olix0r.net/sealab/service"
)

// itemKey is the key of the gate's one item, and maxWhat bounds its text below
// the bound of a list.
const (
	itemKey = "flaky-tests"
	maxWhat = 4000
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

// fileItem files the item of the flaky tests in the list of items that the
// realm holds, or closes it when no test flaked. A realm with no list, or a
// list that does not answer, breaks nothing.
func (g *gate) fileItem(ctx context.Context) {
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
	for _, s := range list.Services {
		if s.Protocol != itemservice.Protocol {
			continue
		}
		if what := g.whatFlaked(); what != "" {
			_, err = g.tasks.post(ctx, s.Service+"/File", map[string]string{"key": itemKey, "for": "sealab", "what": what})
		} else if _, err = g.tasks.post(ctx, s.Service+"/Close", map[string]string{"key": itemKey}); isCode(err, service.NotFound) {
			err = nil
		}
		if err != nil {
			g.logger.Warn("no item: the list does not take it", slog.String("list", s.Service), slog.Any("error", err))
		}
		return
	}
}
