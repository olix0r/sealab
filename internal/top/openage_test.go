package top

import (
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// aged is an open span that started age ago.
func aged(path, speaker, id, parent, name string, age time.Duration) readapi.Span {
	s := sp(path, speaker, id, parent, name, 0, 0)
	s.Start, s.Open = time.Now().Add(-age).Format(time.RFC3339Nano), true
	return s
}

// ageMark is the age of an open span, which follows the word.
var ageMark = regexp.MustCompile(`open +\d`)

// An open span shows "open" and its age, and a line of repeats with no ended
// span the age of its earliest open span. A span of a task that ended, or that
// the lists do not hold, shows "open" alone. The word stands at one cell of the
// screen on each line, also at a narrow one.
func TestAnOpenSpanShowsItsAge(t *testing.T) {
	spans := []readapi.Span{
		aged(dPath, "system", sid(1), "", otlp.TaskSpanName, 2*time.Hour+14*time.Minute+30*time.Second),
		aged(dPath, "task", sid(5), sid(1), "nap", 10*time.Minute),
		aged(dPath, "task", sid(6), sid(1), "nap", time.Hour+7*time.Minute+30*time.Second),
		aged(w1Path, "system", sid(2), "", otlp.TaskSpanName, 3*24*time.Hour+4*time.Hour+30*time.Minute),
		aged(w2Path, "system", sid(3), "", otlp.TaskSpanName, 5*time.Hour),
		aged("/r/d/gone", "system", sid(4), "", otlp.TaskSpanName, 6*time.Hour),
	}
	for _, width := range []int{140, 40} {
		h := traceHost(spans)
		sim, _ := traceScreen(t, serveHost(t, h), width, 30, "")
		wait(t, sim, "gone", "open")
		// The driver started last, so its line is the last.
		for range 3 {
			key(sim, tcell.KeyDown, 0)
		}
		key(sim, tcell.KeyRight, 0)
		// The realm of a task takes the room of the names on the narrow screen.
		lines := []string{
			wait(t, sim, "open 2h14m"),
			wait(t, sim, "×2", "open 1h07m"),
			wait(t, sim, "open 3d04h"),
		}
		var bare []string
		for _, l := range text(sim) {
			if strings.Contains(l, "open") && !ageMark.MatchString(l) {
				bare = append(bare, l)
			}
		}
		if len(bare) != 2 {
			t.Fatalf("at %d cells, %d lines show open alone, want those of the ended and of the unlisted task:\n%s", width, len(bare), strings.Join(text(sim), "\n"))
		}
		at := -1
		for _, l := range append(lines, bare...) {
			got := utf8.RuneCountInString(l[:strings.Index(l, "open")])
			if at >= 0 && got != at {
				t.Errorf("at %d cells, open stands at the cells %d and %d:\n%s", width, at, got, strings.Join(text(sim), "\n"))
			}
			at = got
		}
	}
}

// The age counts up while the view shows the span, and stops when the lists
// say that the task ended.
func TestTheAgeOfAnOpenSpanCountsUpUntilItsTaskEnds(t *testing.T) {
	h := traceHost([]readapi.Span{aged(w1Path, "system", sid(1), "", otlp.TaskSpanName, 0)})
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "worker", "open 1s")
	wait(t, sim, "worker", "open 2s")
	h.mu.Lock()
	h.tasks = strings.Replace(teamTasks, `"label":"worker","state":"running"`, `"label":"worker","state":"exited"`, 1)
	h.mu.Unlock()
	waitFor(t, "no age", func() bool {
		l := wait(t, sim, "worker", "open")
		return !ageMark.MatchString(l)
	})
}

// A task that starts has an age, and so does the caller's own task at a task's
// socket, whose spans are at "/".
func TestAStartingTaskAndTheCallersOwnHaveAnAge(t *testing.T) {
	h := traceHost([]readapi.Span{
		aged(w1Path, "system", sid(1), "", otlp.TaskSpanName, time.Hour+30*time.Second),
		aged("/", "system", sid(2), "", otlp.TaskSpanName, 2*time.Hour+30*time.Second),
	})
	h.self = "d"
	h.tasks = strings.Replace(teamTasks, `"label":"worker","state":"running"`, `"label":"worker","state":"starting"`, 1)
	sim, _ := traceScreen(t, serveHost(t, h), 140, 30, "")
	wait(t, sim, "worker", "open 1h00m")
	wait(t, sim, "open 2h00m")
}

// A removed realm reads the lists no more: its view shows no age, which would
// count with lists that are old.
func TestTheViewOfARemovedRealmShowsNoAge(t *testing.T) {
	life := aged(dPath, "system", sid(1), "", otlp.TaskSpanName, time.Hour+30*time.Second)
	h := realmHost(map[string][]readapi.Span{traceA: {life}})
	h.byPath = map[string][]string{"/r": {exportLine(dPath, otlpSpan(traceA, sid(1), otlp.TaskSpanName))}}
	var gone bool
	h.realmShow = func(id string) (int, string) {
		if gone {
			return 404, `{"code":"not_found","message":"no realm"}`
		}
		return teamRealm(id)
	}
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Realm, ID: "r"}, 140, 30)
	wait(t, sim, "driver", "open 1h00m")
	h.mu.Lock()
	gone = true
	h.mu.Unlock()
	wait(t, sim, "the realm is removed")
	waitFor(t, "no age", func() bool { return !ageMark.MatchString(wait(t, sim, "driver", "open")) })
}

// The text of an open span has one width at each age, so that the column does
// not move as the age counts up.
func TestTheTextOfAnOpenSpanHasOneWidth(t *testing.T) {
	day := 24 * time.Hour
	for _, c := range []struct {
		age  time.Duration
		want string
	}{
		{-time.Second, "open 0s    "},
		{999 * time.Millisecond, "open 0s    "},
		{59 * time.Second, "open 59s   "},
		{time.Minute, "open 1m00s "},
		{time.Hour - time.Second, "open 59m59s"},
		{time.Hour, "open 1h00m "},
		{day - time.Second, "open 23h59m"},
		{day, "open 1d00h "},
		{100*day - time.Second, "open 99d23h"},
		{100 * day, "open 100d  "},
		{99999 * day, "open 99999d"},
	} {
		if got := openText(c.age); got != c.want {
			t.Errorf("openText(%v) = %q, want %q", c.age, got, c.want)
		}
	}
}
