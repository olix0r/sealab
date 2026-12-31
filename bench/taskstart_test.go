package main

// The benchmark of docs/notes/task-start.md, whose method that note gives. It
// runs in a task, and starts tasks in the realms that TASK_START_REALMS names.
// It reads the steps of a start from times that the start leaves: the
// benchmark's own clock, and the times of files that each task reads in
// itself. A task shares the clock of the kernel with its caller.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	// taskStartRealms names realms below this one, joined by commas.
	taskStartRealms = "TASK_START_REALMS"

	// markPaths are the files whose times say how far a start has come. The
	// Linker makes the realm directory and then its socket. The Runner makes
	// task.sock after its checks, right before it starts the unit. podman
	// writes .containerenv when it creates the container. The runtime makes
	// the cgroup of the container.
	realmDirMark  = "/run/sealab"
	realmSockMark = "/run/sealab/sealab.sock"
	taskSockMark  = "/run/sealab/task.sock"
	containerMark = "/run/.containerenv"
	cgroupMark    = "/sys/fs/cgroup"

	// markScript is the program of a measured task.
	markScript = `date +%s.%N
stat -c '%n %.9W %.9Y' ` + realmDirMark + ` ` + realmSockMark + ` ` + taskSockMark + ` ` + containerMark + ` ` + cgroupMark + `
date +%s.%N`
)

// marks are the times that markScript printed.
type marks struct {
	first, last time.Time
	// born and changed hold the birth and the modification of each path. A
	// file system with no birth gives the zero time.
	born, changed map[string]time.Time
}

// parseEpoch reads seconds since 1970 with a fraction, as date and stat print
// them. It gives the zero time for 0.
func parseEpoch(s string) (time.Time, error) {
	whole, fraction, _ := strings.Cut(s, ".")
	sec, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	nsec, err := strconv.ParseInt((fraction + "000000000")[:9], 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	if sec == 0 && nsec == 0 {
		return time.Time{}, nil
	}
	return time.Unix(sec, nsec), nil
}

func parseMarks(out string) (marks, error) {
	m := marks{born: map[string]time.Time{}, changed: map[string]time.Time{}}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return m, fmt.Errorf("the task printed no marks: %q", out)
	}
	var err error
	if m.first, err = parseEpoch(lines[0]); err != nil {
		return m, err
	}
	if m.last, err = parseEpoch(lines[len(lines)-1]); err != nil {
		return m, err
	}
	for _, line := range lines[1 : len(lines)-1] {
		f := strings.Fields(line)
		if len(f) != 3 {
			return m, fmt.Errorf("a mark has not three fields: %q", line)
		}
		if m.born[f[0]], err = parseEpoch(f[1]); err != nil {
			return m, err
		}
		if m.changed[f[0]], err = parseEpoch(f[2]); err != nil {
			return m, err
		}
	}
	return m, nil
}

func TestParseMarks(t *testing.T) {
	m, err := parseMarks("10.000000001\n/run/sealab 9.5 9.7\n/sys/fs/cgroup 0.000000000 9.9\n11.5\n")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ got, want time.Time }{
		"first":     {m.first, time.Unix(10, 1)},
		"last":      {m.last, time.Unix(11, 500000000)},
		"born":      {m.born["/run/sealab"], time.Unix(9, 500000000)},
		"changed":   {m.changed["/run/sealab"], time.Unix(9, 700000000)},
		"no birth":  {m.born["/sys/fs/cgroup"], time.Time{}},
		"of no one": {m.changed["/sys/fs/cgroup"], time.Unix(9, 900000000)},
	} {
		if !c.got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", name, c.got, c.want)
		}
	}
	if _, err := parseMarks("10.0\n"); err == nil {
		t.Error("one line gives no error")
	}
}

// startSteps are the steps of one start and end, in order. Each ends where the
// next one starts, so their sum is the total.
var startSteps = []string{
	"ask",     // the start of the caller, to the Linker's realm directory
	"checks",  // to task.sock: the Linker's record and hand-over, and the Runner's checks
	"create",  // to .containerenv: the unit, and podman up to the container
	"run",     // to the program: the runtime, sealab-tether and the proxy
	"program", // the program itself
	"status",  // to the status of the task at the caller
	"settle",  // to the answer of Wait: the end of the unit, and the Linker's end
}

// postTask calls an endpoint of /sys/task as the command line does, on a
// client of its own.
func postTask(endpoint string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	c := &http.Client{Transport: connectclient.New(realmSocket, ""), Timeout: time.Minute}
	resp, err := c.Post("http://sealab/sys/task/"+endpoint, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s: %s", endpoint, resp.Status, got)
	}
	return json.Unmarshal(got, out)
}

// startOnce runs markScript in a task of realm, as "sealab task run" does, and
// returns the length of each step, the time of the switch after the start of
// the caller, and the time of the Remove of the task.
func startOnce(ctx context.Context, realm, image string) (steps map[string]time.Duration, err error) {
	start, err := json.Marshal(map[string]any{"realm": realm, "image": image, "args": []string{"sh", "-c", markScript}})
	if err != nil {
		return nil, err
	}
	began := time.Now()
	run, err := connectclient.New(realmSocket, "").Run(ctx, "/sys/task/Run", append(start, '\n'))
	if err != nil {
		return nil, err
	}
	defer run.Close()
	switched := time.Now()
	var out, log bytes.Buffer
	var status time.Time
	for status.IsZero() {
		kind, payload, err := run.Next()
		if err != nil {
			return nil, fmt.Errorf("task %s: %w: %s", run.ID, err, log.String())
		}
		switch kind {
		case service.FrameOutput:
			out.Write(payload)
		case service.FrameLog:
			log.Write(payload)
		case service.FrameStatus:
			status = time.Now()
		case service.FrameError:
			return nil, fmt.Errorf("task %s: %s", run.ID, payload)
		}
	}
	var task struct{ State string }
	if err := postTask("Wait", map[string]any{"task": run.ID, "timeout_seconds": 10}, &task); err != nil {
		return nil, err
	}
	settled := time.Now()
	var none struct{}
	if err := postTask("Remove", map[string]any{"task": run.ID}, &none); err != nil {
		return nil, err
	}
	removed := time.Since(settled)
	m, err := parseMarks(out.String())
	if err != nil {
		return nil, fmt.Errorf("task %s: %w: %s", run.ID, err, log.String())
	}
	at := []time.Time{began, m.born[realmDirMark], m.changed[taskSockMark], m.born[containerMark], m.first, m.last, status, settled}
	steps = map[string]time.Duration{"total": settled.Sub(began), "switch": switched.Sub(began), "remove": removed}
	for i, name := range startSteps {
		if at[i].IsZero() || at[i+1].IsZero() {
			return nil, fmt.Errorf("task %s: no time for the step %s", run.ID, name)
		}
		steps[name] = at[i+1].Sub(at[i])
	}
	// The socket of the realm directory, and the cgroup of the container, split
	// no step. They say where inside one the time goes.
	steps["ask-to-socket"] = m.changed[realmSockMark].Sub(began)
	steps["create-to-cgroup"] = m.changed[cgroupMark].Sub(m.born[containerMark])
	return steps, nil
}

func median(d []time.Duration) float64 {
	slices.Sort(d)
	mid := d[len(d)/2]
	if len(d)%2 == 0 {
		mid = (mid + d[len(d)/2-1]) / 2
	}
	return float64(mid) / float64(time.Millisecond)
}

// BenchmarkTaskStart starts one task after another in each realm of
// TASK_START_REALMS, and reports the median of each step in milliseconds. One
// run before the measure fills what the Runner keeps for a start of the same
// shape.
func BenchmarkTaskStart(b *testing.B) {
	realms := os.Getenv(taskStartRealms)
	if realms == "" {
		b.Skip("needs realms below this one in " + taskStartRealms)
	}
	image := os.Getenv("TASK_START_IMAGE")
	if image == "" {
		image = "dev"
	}
	for _, realm := range strings.Split(realms, ",") {
		b.Run(realm, func(b *testing.B) {
			if _, err := startOnce(b.Context(), realm, image); err != nil {
				b.Fatal(err)
			}
			all := map[string][]time.Duration{}
			for b.Loop() {
				steps, err := startOnce(b.Context(), realm, image)
				if err != nil {
					b.Fatal(err)
				}
				for name, d := range steps {
					all[name] = append(all[name], d)
				}
			}
			for name, d := range all {
				b.ReportMetric(median(d), name+"-ms")
			}
		})
	}
}

// BenchmarkTaskStartCLI is "sealab task run" of true in each realm of
// TASK_START_REALMS, the start row of bench, and the removal of no task. Its
// version sub-benchmark is the start and the end of the command line alone.
func BenchmarkTaskStartCLI(b *testing.B) {
	realms := os.Getenv(taskStartRealms)
	if realms == "" {
		b.Skip("needs realms below this one in " + taskStartRealms)
	}
	image := os.Getenv("TASK_START_IMAGE")
	if image == "" {
		image = "dev"
	}
	time1 := func(b *testing.B, args ...string) (time.Duration, string) {
		cmd := exec.CommandContext(b.Context(), "sealab", args...)
		var out, errs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errs
		began := time.Now()
		if err := cmd.Run(); err != nil {
			b.Fatalf("%v: %s", err, errs.String())
		}
		return time.Since(began), out.String()
	}
	b.Run("version", func(b *testing.B) {
		var all []time.Duration
		for b.Loop() {
			d, _ := time1(b, "version")
			all = append(all, d)
		}
		b.ReportMetric(median(all), "wall-ms")
	})
	for _, realm := range strings.Split(realms, ",") {
		b.Run(realm, func(b *testing.B) {
			time1(b, "task", "run", "--realm", realm, image, "--", "true")
			var all []time.Duration
			for b.Loop() {
				d, _ := time1(b, "task", "run", "--realm", realm, image, "--", "true")
				all = append(all, d)
			}
			b.ReportMetric(median(all), "wall-ms")
		})
	}
}
