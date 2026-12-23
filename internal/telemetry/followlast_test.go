package telemetry

import (
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// models reads n lines of f and returns the model of each, or gone.
func models(t *testing.T, f *follower, n int) string {
	t.Helper()
	var got []string
	for range n {
		line := f.next()
		if line["gone"] == true {
			got = append(got, "gone")
		} else {
			got = append(got, modelOf(t, line))
		}
	}
	return strings.Join(got, " ")
}

// With last N, the answer starts with the Nth newest export and goes on with
// each export that comes. With fewer than N exports it starts with the oldest.
func TestFollowLastStartsWithTheNewestExports(t *testing.T) {
	for name, c := range map[string]struct{ last, want string }{
		"smaller": {"2", "four five"},
		"equal":   {"5", "one two three four five"},
		"greater": {"9", "one two three four five"},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			for _, m := range []string{"one", "two", "three", "four", "five"} {
				send(t, h, "/ab/t1", call{m, noon, 1, 1, 1, 1})
			}
			f := follow(t, h, "/", `{"last":`+c.last+`}`)
			if got := models(t, f, len(strings.Fields(c.want))); got != c.want {
				t.Fatalf("last %s gives %q, want %q", c.last, got, c.want)
			}
			f.none()
			// An export that comes is given once, after the others.
			send(t, h, "/ab/t1", call{"six", noon, 1, 1, 1, 1})
			if got := models(t, f, 1); got != "six" {
				t.Fatalf("the export that came is %q, want six", got)
			}
			f.none()
		})
	}
}

// The count is of the exports of the path and of the signals that the call
// asks. The path /ab is no start of the path /abc by name.
func TestFollowLastCountsOnlyTheExportsAsked(t *testing.T) {
	h, _, _ := newService(t, nil)
	logs := func() {
		if w := export(h, "/ab/t1", "Logs", "application/json", `{"resourceLogs":[{}]}`); w.Code != http.StatusOK {
			t.Fatal(w.Body)
		}
	}
	send(t, h, "/ab/t1", call{"one", noon, 1, 1, 1, 1})
	send(t, h, "/ab/t1", call{"two", noon, 1, 1, 1, 1})
	send(t, h, "/abc/t2", call{"other", noon, 1, 1, 1, 1})
	logs()
	send(t, h, "/zz/t3", call{"elsewhere", noon, 1, 1, 1, 1})
	logs()
	f := follow(t, h, "/", `{"path":"/ab","signals":["traces"],"last":2}`)
	if got := models(t, f, 2); got != "one two" {
		t.Fatalf("last 2 of /ab gives %q, want one two", got)
	}
	f.none()
	// The caller /ab reads its own path alone, and counts as /.
	g := follow(t, h, "/ab", `{"signals":["traces"],"last":1}`)
	if line := g.next(); modelOf(t, line) != "two" || line["path"] != "/t1" {
		t.Fatalf("the caller /ab gets %v, want the export of /t1 alone", line)
	}
	g.none()
	// Exports of other paths and signals between the N do not count.
	if line := follow(t, h, "/", `{"signals":["logs"],"last":1}`).next(); line["signal"] != "logs" {
		t.Fatalf("the signal logs gives %v", line)
	}
}

// A reader with last has no line gone for what went before its first read,
// and after that it has each line that a reader with no cursor has.
func TestFollowLastSaysEachLossAfterItsFirstRead(t *testing.T) {
	for name, c := range map[string]struct {
		removed map[int]int
		last    string
		want    string
	}{
		"before the call":      {nil, "3", "three four five"},
		"more than are kept":   {nil, "9", "three four five"},
		"after the first read": {map[int]int{1: 4}, "3", "three gone five"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, nil)
			for _, m := range []string{"one", "two", "three", "four", "five"} {
				send(t, f.h, "/ab/t1", call{m, noon, 1, 1, 1, 1})
			}
			removeUpTo(t, f, 2)
			betweenReads = func(i int) {
				if upto, ok := c.removed[i]; ok {
					delete(c.removed, i)
					removeUpTo(t, f, upto)
				}
			}
			t.Cleanup(func() { betweenReads = func(int) {} })
			fl := follow(t, f.h, "/", `{"last":`+c.last+`}`)
			if got := models(t, fl, len(strings.Fields(c.want))); got != c.want {
				t.Fatalf("Follow gives %q, want %q", got, c.want)
			}
			fl.none()
		})
	}
}

// A last that is none of 1 to 10000, or that comes with a cursor, is refused.
func TestFollowLastRefusesWhatIsNoCount(t *testing.T) {
	h, _, _ := newService(t, nil)
	for _, body := range []string{`{"last":0}`, `{"last":-1}`, `{"last":10001}`, `{"last":1.5}`, `{"last":"3"}`, `{"last":3,"cursor":"0"}`} {
		w := servicetest.Serve(h, "/ab", "POST", "/"+readName+"/Follow", body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), service.InvalidArgument) {
			t.Errorf("Follow %s: the answer is %d %s, want 400 invalid_argument", body, w.Code, w.Body)
		}
	}
	for _, last := range []string{"10001", "1.5", `"3"`, "0"} {
		w := servicetest.Serve(h, "/ab", "POST", "/"+readName+"/Follow", `{"last":`+last+`}`)
		if !strings.Contains(w.Body.String(), "1 to 10000") || strings.Contains(w.Body.String(), "Go struct") {
			t.Errorf("last %s: the message is %s, want the range 1 to 10000", last, w.Body)
		}
	}
	follow(t, h, "/ab", `{"last":1e3}`)
	follow(t, h, "/ab", `{"last":10000}`)
	follow(t, h, "/ab", `{"last":1}`)
}
