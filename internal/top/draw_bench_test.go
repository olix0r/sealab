package top

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/rivo/tview"

	"sealab/internal/rex"
	"sealab/internal/telemetry/readapi"
)

// The tree of 200 lines of `sealab top`, drawn on a screen of 140 by 210.
func BenchmarkDrawTree(b *testing.B) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	v := newView(ctx, newClient(""))
	snap := &snapshot{at: time.Now(), realms: []realm{{ID: "rrrr0001", Name: "team"}}, reader: "x"}
	states := []string{"running", "exited", "failed", "stopped"}
	for i := range 198 {
		n := uint64(i * 1000)
		snap.tasks = append(snap.tasks, task{ID: fmt.Sprintf("tttt%04d", i), Realm: "team", Label: "work", State: states[i%4], MemoryBytes: &n, CPUUsec: &n})
		snap.rows = append(snap.rows, readapi.UsageRow{Path: fmt.Sprintf("/rrrr0001/tttt%04d", i), Model: fmt.Sprintf("m%d", i%3), Calls: int64(i), OutputTokens: int64(i)})
	}
	v.endedShown = true
	v.update(snap, nil)
	sim := initialized(140, 210)
	v.tree.SetRect(0, 0, 140, 210)
	b.ResetTimer()
	for range b.N {
		v.fillTree()
		v.tree.Draw(sim)
	}
}

// The tree of 200 spans of a trace, drawn on a screen of 140 by 210.
func BenchmarkDrawTraceTree(b *testing.B) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := tview.NewApplication()
	c := newClient("")
	tv := newTraceView(ctx, app, c, newNav(ctx, app, c, nil), rex.View{ID: traceA}, nil)
	spans := agentTrace(leadPath, 0, 66, false)
	tv.take1(traceRead{snap: &snapshot{at: time.Now(), reader: "x"}, parts: []tracePart{{id: traceA, spans: spans}}, got: true, path: leadPath, at: time.Now()})
	for _, s := range tv.tr.spans {
		tv.unfold[s.key] = true
	}
	tv.rebuild()
	if len(tv.lines) < 200 {
		b.Fatalf("%d lines", len(tv.lines))
	}
	sim := initialized(140, 210)
	tv.tree.SetRect(0, 0, 140, 210)
	b.ResetTimer()
	for range b.N {
		tv.fillTree()
		tv.tree.Draw(sim)
	}
}
