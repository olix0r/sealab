package top

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// tview takes a click as a double click when the click before it is at most
// tview.DoubleClickInterval of real time ago. TestMain sets a time that no run
// reaches, so that the order of the clicks alone says which each one is, on a
// fast machine and on a busy one. tap and clickAt give that order. It is set
// once, before any test, because the views read it on their own goroutines.
func TestMain(m *testing.M) {
	tview.DoubleClickInterval = 24 * time.Hour
	os.Exit(m.Run())
}

// host is a stand-in for the Linker's socket: the listing of services, the
// lists of realms and of tasks, and a read service with Usage and Follow.
// No span or name of it is of a real session.
type host struct {
	mu sync.Mutex
	// read is the name of the read service, or empty for none.
	read   string
	realms string
	tasks  string
	usage  readapi.UsageOutput
	// parts, when it has any, are the answers of Usage by the value of
	// after: the first is for no after, and each next one for the more of
	// the one before.
	parts map[string]readapi.UsageOutput
	// asked lists the value of after of each call of Usage.
	asked []string
	// usageBy, when set, answers Usage from its input, and usageIn lists
	// the input of each call.
	usageBy func(in readapi.UsageInput) readapi.UsageOutput
	usageIn []readapi.UsageInput
	// usageError, when set, is the message of an error that Usage answers.
	usageError string
	// failList makes the list of the realms answer an error.
	failList bool
	// followed lists the body of each call of Follow.
	followed []string
	// first, when set, is a line that each Follow gives before its feed.
	first string
	// feed, when set, gives the lines of each Follow: the answer ends when
	// feed is closed. Without it, a Follow gives no line until the caller
	// ends it.
	feed chan string
	// show, when set, answers Show of a task: the status and the body.
	show func(id string) (int, string)
	// self, when set, is the id of the caller's task: the host is then a
	// task's socket.
	self string
	// selfSandbox says that the realm of that task is under sandbox.
	selfSandbox bool
	// realmShow, when set, answers Show of a realm: the status and the body.
	realmShow func(id string) (int, string)
	// explain answers Explain for a path of a realm.
	explain func(realm, path string) string
	// shows lists the task of each call of Show, and taskLists counts the
	// calls of the list of the tasks.
	shows     []string
	taskLists int
	// trace, when set, answers Trace: it gets the input and gives the
	// answer. traced lists the input of each call.
	trace func(in readapi.TraceInput) readapi.TraceOutput
	// calls, when set, answers Calls, and else the read service has no such
	// endpoint.
	calls func(in readapi.CallsInput) readapi.CallsOutput
	// failTrace makes Trace answer an error, and failTraces does so for the
	// traces that it names.
	failTrace  bool
	failTraces map[string]bool
	traced     []readapi.TraceInput
	// spans, when set with pagedTrace, are the spans that Trace gives in
	// parts of 1000; a test sets them under mu.
	spans []readapi.Span
	// byPath holds the lines that a Follow of a path gives first, and then
	// the call lives until the caller ends it.
	byPath map[string][]string
	// describe holds the description that GET gives for a name of the root,
	// by the service's name.
	describe map[string]string
	// output, when set, answers Output of a task. It runs without mu.
	output http.HandlerFunc
	// before, when set, runs before each answer, without mu.
	before func(method, path string, body []byte)
	// listed holds more entries of the listing of GET /, each with "," first.
	listed string
}

func (h *host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/sys/task/Output" && h.output != nil {
		h.output(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	if h.before != nil {
		h.before(r.Method, r.URL.Path, body)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == "GET" && r.URL.Path == "/":
		// The service that does not answer is the first by name, so a
		// reader that took it would have no usage.
		services := `{"service":"/sys/realm","protocol":"sealab.olix0r.net/realm/v1"},{"service":"/a.other","protocol":"` + readapi.Protocol + `","error":{"code":"unavailable","message":"down"}}` + `,{"service":"/a.server","protocol":"` + readapi.Protocol + `","server":true}` + h.listed
		if h.read != "" {
			services += `,{"service":"/` + h.read + `","protocol":"` + readapi.Protocol + `"}`
		}
		realm := ""
		if h.self != "" {
			realm = `"realm":{"name":"team","task":"` + h.self + `","sandbox":` + strconv.FormatBool(h.selfSandbox) + `},`
		}
		io.WriteString(w, `{"about":"x",`+realm+`"services":[`+services+`]}`)
	case r.Method == "GET" && h.describe[strings.TrimPrefix(r.URL.Path, "/")] != "":
		io.WriteString(w, h.describe[strings.TrimPrefix(r.URL.Path, "/")])
	case r.Method == "GET" && r.URL.Path == "/sys/telemetry/read" && h.read == "sys/telemetry/read":
		io.WriteString(w, `{"service":"/sys/telemetry/read","protocol":"`+readapi.Protocol+`"}`)
	case r.URL.Path == "/sys/realm/List" && h.failList:
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"code":"unavailable","message":"the Runner does not answer"}`)
	case r.URL.Path == "/sys/realm/List":
		// As the Linker, the host gives a realm's figures only to a call
		// that asks for them; the view needs them, so this stand-in
		// refuses a call that does not.
		var in struct{ Usage bool }
		json.Unmarshal(body, &in)
		if !in.Usage {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"code":"invalid_argument","message":"the view of the realms asks for usage"}`)
			return
		}
		io.WriteString(w, h.realms)
	case r.URL.Path == "/sys/realm/Explain":
		if h.explain != nil {
			var in struct{ Realm, Path string }
			json.Unmarshal(body, &in)
			io.WriteString(w, h.explain(in.Realm, in.Path))
			break
		}
		// Each path that a view asks of reaches a set.
		io.WriteString(w, `{"steps":[],"end":"set"}`)
	case r.URL.Path == "/sys/realm/Show":
		var in struct{ Realm string }
		json.Unmarshal(body, &in)
		if h.realmShow == nil {
			// The root is always there, as at the Linker.
			if in.Realm != "" {
				w.WriteHeader(404)
				io.WriteString(w, `{"code":"not_found","message":"no such realm"}`)
				break
			}
			io.WriteString(w, `{"services":[]}`)
			break
		}
		status, answer := h.realmShow(in.Realm)
		w.WriteHeader(status)
		io.WriteString(w, answer)
	case r.URL.Path == "/sys/task/Show" && h.show != nil:
		var in struct{ Task string }
		json.Unmarshal(body, &in)
		h.shows = append(h.shows, in.Task)
		status, answer := h.show(in.Task)
		w.WriteHeader(status)
		io.WriteString(w, answer)
	case r.URL.Path == "/sys/task/List":
		h.taskLists++
		// As the Linker, the host gives the figures of the memory and the
		// processor only to a call that asks for them.
		var in struct{ Usage bool }
		json.Unmarshal(body, &in)
		if in.Usage {
			io.WriteString(w, h.tasks)
			break
		}
		var tasks map[string][]map[string]any
		json.Unmarshal([]byte(h.tasks), &tasks)
		for _, task := range tasks["tasks"] {
			delete(task, "memory_bytes")
			delete(task, "cpu_usec")
		}
		json.NewEncoder(w).Encode(tasks)
	case h.read != "" && r.URL.Path == "/"+h.read+"/Usage":
		var in readapi.UsageInput
		json.Unmarshal(body, &in)
		h.asked = append(h.asked, in.After)
		h.usageIn = append(h.usageIn, in)
		switch {
		case h.usageError != "":
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]string{"code": "unavailable", "message": h.usageError})
		case h.usageBy != nil:
			json.NewEncoder(w).Encode(h.usageBy(in))
		case h.parts != nil:
			json.NewEncoder(w).Encode(h.parts[in.After])
		default:
			json.NewEncoder(w).Encode(h.usage)
		}
	case h.read != "" && h.trace != nil && r.URL.Path == "/"+h.read+"/Trace":
		var in readapi.TraceInput
		json.Unmarshal(body, &in)
		h.traced = append(h.traced, in)
		if h.failTrace || h.failTraces[in.TraceID] {
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]string{"code": "unavailable", "message": "no store"})
			break
		}
		json.NewEncoder(w).Encode(h.trace(in))
	case h.read != "" && h.calls != nil && r.URL.Path == "/"+h.read+"/Calls":
		var in readapi.CallsInput
		json.Unmarshal(body, &in)
		json.NewEncoder(w).Encode(h.calls(in))
	case h.read != "" && r.URL.Path == "/"+h.read+"/Follow":
		h.followed = append(h.followed, string(body))
		var asked struct {
			Path string
			Once bool
		}
		json.Unmarshal(body, &asked)
		feed, first, lines := h.feed, h.first, h.byPath[asked.Path]
		h.mu.Unlock()
		defer h.mu.Lock()
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		if first != "" {
			io.WriteString(w, first+"\n")
		}
		for _, l := range lines {
			io.WriteString(w, l+"\n")
		}
		w.(http.Flusher).Flush()
		// With once, the answer ends after the exports that the host holds.
		if asked.Once {
			return
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case l, ok := <-feed:
				if !ok {
					return
				}
				io.WriteString(w, l+"\n")
				w.(http.Flusher).Flush()
			}
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found","message":"no such service"}`)
	}
}

// cursors returns the cursor of each call of Follow, in order.
func (h *host) cursors() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, b := range h.followed {
		var in struct{ Cursor string }
		json.Unmarshal([]byte(b), &in)
		out = append(out, in.Cursor)
	}
	return out
}

// lasts returns the member last of each call of Follow, in order: 0 for none.
func (h *host) lasts() []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []int
	for _, b := range h.followed {
		var in struct{ Last int }
		json.Unmarshal([]byte(b), &in)
		out = append(out, in.Last)
	}
	return out
}

// follows returns the paths of the calls of Follow, in order.
func (h *host) follows() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, b := range h.followed {
		var in struct {
			Path    string   `json:"path"`
			Signals []string `json:"signals"`
		}
		json.Unmarshal([]byte(b), &in)
		out = append(out, in.Path+" "+strings.Join(in.Signals, ","))
	}
	return out
}

// serveHost serves h as the realm of a stand-in Linker, and returns its socket.
func serveHost(t *testing.T, h *host) string {
	t.Helper()
	return standIn(t, h)
}

// standIn starts a stand-in Linker whose realm h serves, and returns its
// socket.
func standIn(t *testing.T, h http.Handler) string {
	t.Helper()
	l := connecttest.New(t)
	l.Realm(h)
	return l.Socket
}

const (
	twoRealms = `{"realms":[
	 {"id":"rrrr0001","name":"team"},
	 {"id":"rrrr0002","name":"team/sub"},
	 {"id":"rrrr0003","name":"idle"}]}`
	// meteredRealms is twoRealms with the figures of the slices of two of
	// them; idle has none.
	meteredRealms = `{"realms":[
	 {"id":"rrrr0001","name":"team","memory_bytes":26214400,"cpu_usec":3000000},
	 {"id":"rrrr0002","name":"team/sub","memory_bytes":8388608,"cpu_usec":0},
	 {"id":"rrrr0003","name":"idle"}]}`
	fourTasks = `{"tasks":[
	 {"id":"tttt0001","realm":"team","label":"lead","state":"running","memory_bytes":16777216,"cpu_usec":1000000},
	 {"id":"tttt0002","realm":"team","state":"exited"},
	 {"id":"tttt0003","realm":"team/sub","label":"worker","state":"running","memory_bytes":8388608},
	 {"id":"tttt0004","realm":"idle","state":"exited"}]}`
)

func row(path, model string, calls, in, out, cr, cw int64, last string) readapi.UsageRow {
	return readapi.UsageRow{Path: path, Model: model, Calls: calls, InputTokens: in, OutputTokens: out, CacheReadTokens: cr, CacheWriteTokens: cw, First: last, Last: last}
}

// waitMost is how long a test waits for the screen: long, as it bounds a
// test that fails alone, and a run of -race on a loaded host is slow.
const waitMost = 30 * time.Second

// screen runs the view of the socket on a simulation screen of 140 by 30,
// until the end of the test, and returns the screen and the end of Run.
func screen(t *testing.T, socket string, opts ...Option) (tcell.SimulationScreen, <-chan error) {
	t.Helper()
	sim := initialized(140, 30)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	ended := make(chan struct{})
	go func() {
		done <- Run(ctx, socket, sim, opts...)
		close(ended)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Error("the view did not end")
		}
	})
	return sim, done
}

// initialized returns a simulation screen of width by height, started:
// Run takes a screen that its caller started.
func initialized(width, height int) tcell.SimulationScreen {
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		panic(err)
	}
	sim.SetSize(width, height)
	return sim
}

// text returns the lines of the screen.
func text(sim tcell.SimulationScreen) []string {
	cells, w, h := sim.GetContents()
	// GetContents gives the screen's own cells, which Show writes under
	// the screen's lock, so the read holds that lock too.
	lock := sim.(sync.Locker)
	lock.Lock()
	defer lock.Unlock()
	lines := make([]string, h)
	for y := range h {
		var b strings.Builder
		for x := range w {
			b.WriteString(cellText(cells[y*w+x]))
		}
		lines[y] = b.String()
	}
	return lines
}

// cellText returns the text of a cell, without the joiner that the view
// puts after a "[" (see cell).
func cellText(c tcell.SimCell) string {
	if len(c.Runes) == 0 {
		return " "
	}
	return strings.ReplaceAll(string(c.Runes), "\u034f", "")
}

// styledRow returns the text of each cell of the row of the screen that
// holds x, and the style of each.
func styledRow(t *testing.T, sim tcell.SimulationScreen, x string) ([]string, []tcell.Style) {
	t.Helper()
	y := rowOf(t, sim, x)
	cells, w, _ := sim.GetContents()
	lock := sim.(sync.Locker)
	lock.Lock()
	defer lock.Unlock()
	texts, styles := make([]string, w), make([]tcell.Style, w)
	for i := range w {
		texts[i], styles[i] = cellText(cells[y*w+i]), cells[y*w+i].Style
	}
	return texts, styles
}

// selected waits until the row that holds x is the selected row of the
// tree: its first cell is reversed.
func selected(t *testing.T, sim tcell.SimulationScreen, x string) {
	t.Helper()
	waitFor(t, "the selection on "+x, func() bool {
		for y, l := range text(sim) {
			if !strings.Contains(l, x) {
				continue
			}
			cells, w, _ := sim.GetContents()
			lock := sim.(sync.Locker)
			lock.Lock()
			_, _, attr := cells[y*w+utf8.RuneCountInString(l[:strings.Index(l, x)])].Style.Decompose()
			lock.Unlock()
			return attr&tcell.AttrReverse != 0
		}
		return false
	})
}

// cellOf returns the place of the first cell of x in texts, or -1.
func cellOf(texts []string, x string) int {
	for i := range texts {
		if strings.HasPrefix(strings.Join(texts[i:], ""), x) {
			return i
		}
	}
	return -1
}

// wait waits until a line of the screen holds each of the texts, in that
// order, and returns that line.
func wait(t *testing.T, sim tcell.SimulationScreen, texts ...string) string {
	t.Helper()
	deadline := time.Now().Add(waitMost)
	for {
		for _, l := range text(sim) {
			if inOrder(l, texts) {
				return l
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no line of the screen holds %q:\n%s", texts, strings.Join(text(sim), "\n"))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func inOrder(l string, texts []string) bool {
	for _, x := range texts {
		i := strings.Index(l, x)
		if i < 0 {
			return false
		}
		l = l[i+len(x):]
	}
	return true
}

// waitFor waits until cond holds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitMost)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// rowOf returns the row of the screen whose line holds the text.
func rowOf(t *testing.T, sim tcell.SimulationScreen, x string) int {
	t.Helper()
	wait(t, sim, x)
	for y, l := range text(sim) {
		if strings.Contains(l, x) {
			return y
		}
	}
	return -1
}

func key(sim tcell.SimulationScreen, k tcell.Key, r rune) {
	sim.InjectKey(k, r, tcell.ModNone)
}
