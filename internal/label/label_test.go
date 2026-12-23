//go:build cgo

package label

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// syncBuf is a log that tests read while the service writes.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// clock is the time of a test.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func (c *clock) add(d time.Duration) { c.set(c.Now().Add(d)) }

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, time.UTC)

const (
	subjectA = "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"
	subjectB = "did:plc:cccccccccccccccccccccccc"
	subjectC = "did:plc:dddddddddddddddddddddddd"
)

// rig is one service on a directory of its own, with a clock and a log.
type rig struct {
	t     *testing.T
	dir   string
	clock *clock
	logs  *syncBuf
	mod   []func(*Config)
	l     *Labeler
	h     http.Handler
}

func newRig(t *testing.T, mod ...func(*Config)) *rig {
	t.Helper()
	r := &rig{t: t, dir: t.TempDir(), clock: &clock{t: t0}, logs: &syncBuf{}, mod: mod}
	r.start()
	return r
}

func (r *rig) config() Config {
	c := Config{
		Name: "label", Dir: r.dir, DID: didLabeler, Key: testKey(r.t),
		Values:     []string{"spam", "other"},
		MaxPerHour: 100000, MaxPerSecond: 1000, MaxStreams: 64,
		Log: slog.New(slog.NewTextHandler(r.logs, nil)), Now: r.clock.Now,
	}
	for _, m := range r.mod {
		m(&c)
	}
	return c
}

func (r *rig) start() {
	r.t.Helper()
	l, err := New(r.config())
	if err != nil {
		r.t.Fatal(err)
	}
	r.l = l
	r.h = service.Handler(l.Service())
	r.t.Cleanup(func() { l.Close() })
}

// crash starts the service again on the same directory, and leaves the old
// one as it is: nothing closes it, as at a kill.
func (r *rig) crash() { r.start() }

func (r *rig) post(scope, endpoint, body string, header ...string) *httptest.ResponseRecorder {
	r.t.Helper()
	req := servicetest.NewRequest(scope, "POST", "/label/"+endpoint, body)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	return w
}

func pair(subject, value string) string {
	return fmt.Sprintf(`{"subject":%q,"value":%q}`, subject, value)
}

// change calls Apply or Remove as the root and returns "changed".
func (r *rig) change(endpoint, subject, value string) bool {
	r.t.Helper()
	w := r.post("/", endpoint, pair(subject, value))
	if w.Code != 200 {
		r.t.Fatalf("%s %s %s: %d %s", endpoint, subject, value, w.Code, w.Body)
	}
	var out struct{ Changed bool }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		r.t.Fatal(err)
	}
	return out.Changed
}

func (r *rig) newest() int64 {
	r.t.Helper()
	n, err := r.l.Newest()
	if err != nil {
		r.t.Fatal(err)
	}
	return n
}

func wantError(t *testing.T, w *httptest.ResponseRecorder, status int, code string, parts ...string) {
	t.Helper()
	var e service.Error
	json.Unmarshal(w.Body.Bytes(), &e)
	if w.Code != status || e.Code != code {
		t.Fatalf("answer %d %s, want %d %s", w.Code, w.Body, status, code)
	}
	for _, p := range parts {
		if !strings.Contains(e.Message, p) {
			t.Errorf("the message %q lacks %q", e.Message, p)
		}
	}
}

func factsOf(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	facts, err := service.ReadFacts(w.Result().Trailer)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range facts {
		got = append(got, f.Key+"="+f.Value)
	}
	return got
}

func TestTheServiceStatesItsProtocolAndItsFourEndpoints(t *testing.T) {
	r := newRig(t)
	d := servicetest.Check(t, r.h, "label")
	if d.Protocol != "sealab.olix0r.net/bluesky/label/v1" || Protocol != "sealab.olix0r.net/bluesky/label/v1" {
		t.Errorf("the protocol is %q, and the constant is %q", d.Protocol, Protocol)
	}
	var names []string
	for _, e := range d.Endpoints {
		names = append(names, e.Name)
	}
	if !slices.Equal(names, []string{"Apply", "Remove", "List", "Exclude"}) {
		t.Errorf("the endpoints are %v", names)
	}
}

func TestApplyAndRemoveSayWhetherTheyChangedTheAccount(t *testing.T) {
	r := newRig(t)
	steps := []struct {
		endpoint string
		want     bool
		held     int
	}{
		{"Remove", false, 0}, {"Apply", true, 1}, {"Apply", false, 1}, {"Remove", true, 0}, {"Remove", false, 0}, {"Apply", true, 1},
	}
	for i, s := range steps {
		if got := r.change(s.endpoint, subjectA, "spam"); got != s.want {
			t.Errorf("step %d, %s: changed %v, want %v", i, s.endpoint, got, s.want)
		}
		if got := len(r.list("")); got != s.held {
			t.Errorf("step %d: %d labels hold, want %d", i, got, s.held)
		}
	}
	if n := r.newest(); n != 3 {
		t.Errorf("the log has %d entries; a call that changes nothing writes none, and the three that changed wrote one each", n)
	}
	r.change("Apply", subjectA, "other")
	if got := len(r.list("")); got != 2 {
		t.Errorf("a second value is a second label, and %d hold", got)
	}
}

func TestAnInputOutsideTheFormsIsInvalid(t *testing.T) {
	r := newRig(t)
	for _, c := range []struct{ name, body, want string }{
		{"a value that is not allowed", pair(subjectA, "porn"), `"spam"`},
		{"the other allowed value in the message", pair(subjectA, "porn"), `"other"`},
		{"a subject that is a handle", pair("bot.example", "spam"), "DID"},
		{"a subject that is an at uri", pair("at://"+subjectA+"/app.bsky.feed.post/3kaaaaaaaaaaa", "spam"), "DID"},
		{"an empty subject", pair("", "spam"), "DID"},
		{"a member more", `{"subject":"` + subjectA + `","value":"spam","neg":true}`, ""},
		{"no value", `{"subject":"` + subjectA + `"}`, ""},
	} {
		for _, endpoint := range []string{"Apply", "Remove"} {
			w := r.post("/", endpoint, c.body)
			wantError(t, w, 400, "invalid_argument", c.want)
		}
	}
	if n := r.newest(); n != 0 {
		t.Errorf("the log has %d entries", n)
	}
	if w := r.post("/", "Apply", pair("did:web:example.com", "spam")); w.Code != 200 {
		t.Errorf("a did:web is an account: %d %s", w.Code, w.Body)
	}
}

func TestTwoCallsAtOnceForOnePairMakeOneEntry(t *testing.T) {
	r := newRig(t)
	for _, endpoint := range []string{"Apply", "Remove"} {
		var wg sync.WaitGroup
		var mu sync.Mutex
		changed := 0
		for i := 0; i < 24; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if r.change(endpoint, subjectA, "spam") {
					mu.Lock()
					changed++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if endpoint == "Remove" {
			// The 24 calls of Remove follow a label that holds.
			if changed != 1 || r.newest() != 2 {
				t.Errorf("%s: %d calls changed, and the log has %d entries; want 1 and 2", endpoint, changed, r.newest())
			}
			continue
		}
		if changed != 1 || r.newest() != 1 {
			t.Errorf("%s: %d calls changed, and the log has %d entries; want 1 and 1", endpoint, changed, r.newest())
		}
	}
}

func TestNumbersGrowByOneAlsoAfterAStopWithoutAWarning(t *testing.T) {
	r := newRig(t)
	for i, v := range []string{"spam", "other"} {
		r.change("Apply", subjectA, v)
		if r.newest() != int64(i+1) {
			t.Fatalf("after call %d the newest number is %d", i+1, r.newest())
		}
	}
	r.crash()
	if r.newest() != 2 {
		t.Fatalf("after the stop the newest number is %d, want 2", r.newest())
	}
	r.change("Remove", subjectA, "spam")
	r.change("Apply", subjectB, "spam")
	es, err := r.l.entries(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range es {
		if e.seq != int64(i+1) {
			t.Errorf("entry %d has the number %d", i, e.seq)
		}
	}
	if len(es) != 4 {
		t.Errorf("%d entries, want 4", len(es))
	}
}

func TestAnEntryHoldsTheLabelAndItsSignatureAndTheTimeNeverGoesBack(t *testing.T) {
	r := newRig(t)
	pub := publicKey(t, r.l.PublicKey())
	r.change("Apply", subjectA, "spam")
	r.clock.add(-time.Hour) // the clock goes back
	r.change("Remove", subjectA, "spam")
	r.change("Apply", subjectA, "spam") // the same millisecond again
	r.clock.add(2 * time.Hour)
	r.change("Remove", subjectA, "spam")
	es, err := r.l.entries(0, 100)
	if err != nil || len(es) != 4 {
		t.Fatalf("%d entries, %v", len(es), err)
	}
	prev := ""
	for i, e := range es {
		l := e.label
		if l.Src != didLabeler || l.URI != subjectA || l.Val != "spam" || l.Neg != (i%2 == 1) {
			t.Errorf("entry %d is %+v", i, l)
		}
		if _, err := time.Parse("2006-01-02T15:04:05.000Z", l.CTS); err != nil || len(l.CTS) != 24 {
			t.Errorf("entry %d: cts %q is not 2006-01-02T15:04:05.000Z", i, l.CTS)
		}
		if l.CTS <= prev {
			t.Errorf("entry %d: cts %s is not later than %s", i, l.CTS, prev)
		}
		prev = l.CTS
		// Check the signature as the client of Bluesky does, from the wire.
		vs := decode(t, l.cbor(true), 1)
		checkSig(t, vs[0].(*orderedMap), pub)
	}
	if es[0].label.CTS != "2026-01-02T03:04:05.006Z" {
		t.Errorf("the first cts is %s, the time of the call", es[0].label.CTS)
	}
	if es[3].label.CTS != "2026-01-02T04:04:05.006Z" {
		t.Errorf("after the clock went on, cts is %s, the time of the call", es[3].label.CTS)
	}
}

// list calls List and returns the subjects and values as "subject value".
func (r *rig) list(body string) []string {
	r.t.Helper()
	out, _ := r.listPart(body)
	return out
}

func (r *rig) listPart(body string) ([]string, string) {
	r.t.Helper()
	if body == "" {
		body = "{}"
	}
	// The part is as large as one call gives, so a test that wants all
	// reads parts until no cursor is left.
	var all []string
	for {
		w := r.post("/", "List", body)
		if w.Code != 200 {
			r.t.Fatalf("List %s: %d %s", body, w.Code, w.Body)
		}
		var out struct {
			Labels []struct{ Subject, Value, CTS string }
			Cursor string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			r.t.Fatal(err)
		}
		for _, l := range out.Labels {
			if l.CTS == "" {
				r.t.Errorf("a label without cts: %s", w.Body)
			}
			all = append(all, l.Subject+" "+l.Value)
		}
		if out.Cursor == "" || strings.Contains(body, `"limit"`) {
			return all, out.Cursor
		}
		var in map[string]any
		json.Unmarshal([]byte(body), &in)
		in["cursor"] = out.Cursor
		b, _ := json.Marshal(in)
		body = string(b)
	}
}

func TestListGivesTheLabelsThatHoldInPartsAndAChangeSkipsNoOther(t *testing.T) {
	r := newRig(t)
	subjects := []string{subjectA, subjectB, subjectC, "did:plc:eeeeeeeeeeeeeeeeeeeeeeee", "did:plc:ffffffffffffffffffffffff"}
	for _, s := range subjects {
		r.change("Apply", s, "spam")
	}
	r.change("Apply", subjectA, "other")
	r.change("Remove", subjectB, "spam")
	// Six labels were applied and one removed: five hold.
	if got := r.list(""); len(got) != 5 {
		t.Fatalf("%d labels hold, want 5: %v", len(got), got)
	}
	if got := r.list(`{"value":"other"}`); !slices.Equal(got, []string{subjectA + " other"}) {
		t.Errorf("the labels of one value: %v", got)
	}
	first, cursor := r.listPart(`{"limit":2}`)
	if len(first) != 2 || cursor == "" {
		t.Fatalf("the first part is %v with the cursor %q", first, cursor)
	}
	// A label of the first part goes, one of the rest goes, and one comes.
	r.change("Remove", subjectA, "spam")
	r.change("Remove", subjectC, "spam")
	r.change("Apply", subjectB, "other")
	rest := r.list(fmt.Sprintf(`{"cursor":%q}`, cursor))
	seen := map[string]int{}
	for _, s := range append(first, rest...) {
		seen[s]++
	}
	for _, kept := range []string{"did:plc:eeeeeeeeeeeeeeeeeeeeeeee spam", "did:plc:ffffffffffffffffffffffff spam", subjectA + " other"} {
		if seen[kept] != 1 {
			t.Errorf("%s is in the parts %d times, want once: %v", kept, seen[kept], seen)
		}
	}
	for s, n := range seen {
		if n > 1 {
			t.Errorf("%s is in the parts %d times", s, n)
		}
	}
	if len(r.list(`{"value":"spam","limit":1000}`)) != 2 {
		t.Errorf("two labels of spam hold")
	}
	for _, body := range []string{`{"limit":0}`, `{"limit":1001}`, `{"cursor":"x"}`, `{"value":"porn"}`, `{"cursor":""}`} {
		wantError(t, r.post("/", "List", body), 400, "invalid_argument")
	}
	w := r.post("/", "List", `{"limit":1}`)
	if !strings.Contains(w.Body.String(), `"cursor"`) {
		t.Errorf("an answer with more to give has a cursor: %s", w.Body)
	}
	w = r.post("/", "List", `{"limit":1000}`)
	if strings.Contains(w.Body.String(), `"cursor"`) {
		t.Errorf("an answer with no more has no cursor: %s", w.Body)
	}
}

func TestListGives100LabelsWithNoLimit(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 101; i++ {
		r.change("Apply", fmt.Sprintf("did:plc:%022s%c%c", "aaaaaaaaaaaaaaaaaaaaaa", 'a'+i/26, 'a'+i%26), "spam")
	}
	w := r.post("/", "List", `{}`)
	var out struct {
		Labels []json.RawMessage
		Cursor string
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Labels) != 100 || out.Cursor == "" {
		t.Errorf("%d labels and the cursor %q, want 100 and a cursor", len(out.Labels), out.Cursor)
	}
}

func TestOnlyTheRootExcludesAndAnExclusionRemovesAndRefuses(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxPerHour, c.MaxPerSecond = 1, 1 })
	r.change("Apply", subjectA, "spam")
	// A caller below the root changes nothing.
	wantError(t, r.post("/abc", "Exclude", pair(subjectA, "spam")), 400, "invalid_argument", "root")
	if len(r.list("")) != 1 {
		t.Fatal("a caller below the root excluded a label")
	}
	r.clock.add(2 * time.Second)
	// The bound of the hour holds, and Exclude passes it.
	w := r.post("/", "Exclude", pair(subjectA, "spam"))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"changed":true`) {
		t.Fatalf("Exclude: %d %s", w.Code, w.Body)
	}
	if len(r.list("")) != 0 {
		t.Error("the label holds after its exclusion")
	}
	wantError(t, r.post("/", "Apply", pair(subjectA, "spam")), 400, "invalid_argument", "operator excluded")
	if r.change("Remove", subjectA, "spam") {
		t.Error("Remove of an excluded label changed something")
	}
	// Another value of the account is not excluded; the hour's bound refuses it.
	wantError(t, r.post("/", "Apply", pair(subjectA, "other")), 503, "unavailable")
	// A second Exclude of the pair changes nothing, and no bound holds it back.
	w = r.post("/", "Exclude", pair(subjectA, "spam"))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"changed":false`) {
		t.Errorf("a second Exclude: %d %s", w.Code, w.Body)
	}
	// undo ends the exclusion and applies nothing.
	wantError(t, r.post("/abc", "Exclude", `{"subject":"`+subjectA+`","value":"spam","undo":true}`), 400, "invalid_argument")
	w = r.post("/", "Exclude", `{"subject":"`+subjectA+`","value":"spam","undo":true}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"changed":false`) {
		t.Errorf("undo: %d %s", w.Code, w.Body)
	}
	if len(r.list("")) != 0 {
		t.Error("undo applied the label")
	}
	r.clock.add(2 * time.Hour)
	if !r.change("Apply", subjectA, "spam") {
		t.Error("Apply after undo changed nothing")
	}
	// An exclusion of a pair that does not hold, and survives a stop.
	r.post("/", "Exclude", pair(subjectB, "spam"))
	r.crash()
	wantError(t, r.post("/", "Apply", pair(subjectB, "spam")), 400, "invalid_argument", "operator excluded")
	wantError(t, r.post("/", "Exclude", pair(subjectA, "porn")), 400, "invalid_argument", `"spam"`)
}

func TestTheBoundsRefuseAboveOneAndTheCountsComeFromTheLog(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxPerHour, c.MaxPerSecond = 3, 2 })
	r.change("Apply", subjectA, "spam")
	r.change("Apply", subjectB, "spam")
	w := r.post("/", "Apply", pair(subjectC, "spam"))
	wantError(t, w, 503, "unavailable", "2 changes in a second")
	if got := factsOf(t, w); !slices.Equal(got, []string{"error.type=bound"}) {
		t.Errorf("facts %v", got)
	}
	if r.newest() != 2 {
		t.Error("a refused call changed the log")
	}
	// A call that changes nothing counts against no bound, and is no refusal.
	if r.change("Apply", subjectA, "spam") || r.change("Remove", subjectC, "spam") {
		t.Error("a call that changes nothing changed something")
	}
	r.clock.add(1100 * time.Millisecond)
	r.change("Apply", subjectC, "spam")
	r.clock.add(1100 * time.Millisecond)
	// The count of the hour is 3, and a restart does not clear it.
	r.crash()
	wantError(t, r.post("/", "Remove", pair(subjectC, "spam")), 503, "unavailable", "3 changes in an hour")
	r.clock.add(time.Hour)
	if !r.change("Remove", subjectC, "spam") {
		t.Error("an hour later the call is refused")
	}
}

func TestABoundOfZeroRefusesEachChange(t *testing.T) {
	for _, m := range []func(*Config){
		func(c *Config) { c.MaxPerHour = 0 },
		func(c *Config) { c.MaxPerSecond = 0 },
	} {
		r := newRig(t, m)
		wantError(t, r.post("/", "Apply", pair(subjectA, "spam")), 503, "unavailable", "0 changes")
		// A call that changes nothing is no change, and no bound refuses it.
		if r.change("Remove", subjectA, "spam") {
			t.Error("Remove of a label that does not hold changed something")
		}
	}
}

func TestEachChangeWritesOneLineWithNoSubjectAndARefusalOneLineInAMinute(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxPerSecond = 1 })
	const trace, span = "0af7651916cd43dd8448eb211c80319c", "b7ad6b7169203331"
	tp := "00-" + trace + "-" + span + "-01"
	r.post("/a/b", "Apply", pair(subjectA, "spam"), service.TraceHeader, tp)
	got := r.logs.String()
	for _, want := range []string{"msg=label", "realm=/a/b", "trace_id=" + trace, "parent_span_id=" + span, "value=spam", "neg=false", "seq=1"} {
		if !strings.Contains(got, want) {
			t.Errorf("the line lacks %s: %s", want, got)
		}
	}
	// Two refusals in the second, one line.
	r.post("/a/b", "Apply", pair(subjectB, "spam"))
	r.post("/a/b", "Apply", pair(subjectC, "spam"))
	if n := strings.Count(r.logs.String(), "label refused"); n != 1 {
		t.Errorf("%d lines of refusal in a minute, want 1: %s", n, r.logs)
	}
	r.clock.add(61 * time.Second)
	r.post("/", "Apply", pair(subjectB, "spam")) // changes
	r.clock.add(-100 * time.Millisecond)
	r.post("/", "Apply", pair(subjectC, "spam")) // refused
	if n := strings.Count(r.logs.String(), "label refused"); n != 2 {
		t.Errorf("%d lines of refusal after a minute, want 2: %s", n, r.logs)
	}
	r.clock.add(2 * time.Second)
	r.post("/", "Remove", pair(subjectB, "spam"))
	logs := r.logs.String()
	if !strings.Contains(logs, "neg=true") || !strings.Contains(logs, "bound=second") {
		t.Errorf("the lines of a removal and of a refusal: %s", logs)
	}
	for _, secret := range []string{"bbbbbbbb", "cccccccc", testKeyHex, "0123456789abcdef"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
}

func TestTheDatabaseKeepsTheDIDAndTheKeyOfItsFirstStart(t *testing.T) {
	r := newRig(t)
	r.change("Apply", subjectA, "spam")
	r.l.Close()
	c := r.config()
	c.DID = "did:plc:zzzzzzzzzzzzzzzzzzzzzzzz"
	if _, err := New(c); err == nil || !strings.Contains(err.Error(), "DID") || !strings.Contains(err.Error(), "log") {
		t.Errorf("another DID: error %v", err)
	}
	c = r.config()
	c.Key = secp256k1PrivateKey(t, 2)
	_, err := New(c)
	if err == nil || !strings.Contains(err.Error(), "key") {
		t.Errorf("another key: error %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "0123456789abcdef") {
		t.Error("the error holds the key")
	}
	l, err := New(r.config())
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
}

func TestTheDatabaseIsTheFileOfTheDirectoryAndTheDirectoryHoldsNothingPublic(t *testing.T) {
	r := newRig(t)
	r.change("Apply", subjectA, "spam")
	if _, err := os.Stat(filepath.Join(r.dir, "label.db")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "public")); err == nil {
		t.Error("the library made the directory public; the program does")
	}
}

// httpGet sends a GET to the first socket's handler.
func httpGet(r *rig, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, servicetest.NewRequest("/", "GET", path, ""))
	return w
}
