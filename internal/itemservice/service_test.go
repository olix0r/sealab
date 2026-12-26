package itemservice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// fixture is one list of items in a directory of a test, with its handler and its
// log.
type fixture struct {
	t   *testing.T
	s   *Service
	h   http.Handler
	dir string
	log *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// start starts a list on the directory dir.
func start(t *testing.T, dir string) *fixture {
	t.Helper()
	log := &syncBuffer{}
	s, err := New("atrt", dir, slog.New(slog.NewTextHandler(log, nil)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &fixture{t: t, s: s, h: s.Handler(), dir: dir, log: log}
}

// call calls an endpoint as the caller at scope, and returns the status and the
// answer.
func (l *fixture) call(scope, endpoint, body string) (int, string) {
	w := servicetest.Serve(l.h, scope, "POST", "/atrt/"+endpoint, body)
	return w.Code, strings.TrimSuffix(w.Body.String(), "\n")
}

// file files an item and fails the test unless the answer is the item.
func (l *fixture) file(scope, body string) Item {
	l.t.Helper()
	code, answer := l.call(scope, "File", body)
	if code != http.StatusOK {
		l.t.Fatalf("File %.100s: %d %s", body, code, answer)
	}
	servicetest.Output(l.t, l.h, "atrt", "File", []byte(answer))
	var out struct{ Item Item }
	if err := json.Unmarshal([]byte(answer), &out); err != nil {
		l.t.Fatal(err)
	}
	return out.Item
}

// items is what List gives.
func (l *fixture) items() []Item {
	l.t.Helper()
	code, answer := l.call("/", "List", `{}`)
	if code != http.StatusOK {
		l.t.Fatalf("List: %d %s", code, answer)
	}
	servicetest.Output(l.t, l.h, "atrt", "List", []byte(answer))
	var out struct{ Items []Item }
	if err := json.Unmarshal([]byte(answer), &out); err != nil {
		l.t.Fatal(err)
	}
	return out.Items
}

func (l *fixture) keys() []string {
	l.t.Helper()
	var keys []string
	for _, it := range l.items() {
		keys = append(keys, it.Key)
	}
	return keys
}

// refuse calls an endpoint and fails the test unless the answer is an error of
// the code.
func (l *fixture) refuse(endpoint, body, code string) string {
	l.t.Helper()
	_, answer := l.call("/ab", endpoint, body)
	var e service.Error
	json.Unmarshal([]byte(answer), &e)
	if e.Code != code {
		l.t.Errorf("%s %.100q: %.200s, want %s", endpoint, body, answer, code)
	}
	return answer
}

func filing(key, what, more string) string {
	w, _ := json.Marshal(what)
	return `{"key":"` + key + `","what":` + string(w) + more + `}`
}

func TestTheDescriptionSaysWhatAnItemIs(t *testing.T) {
	d := servicetest.Check(t, start(t, t.TempDir()).h, "atrt")
	if d.Protocol != "sealab.olix0r.net/items/v1" {
		t.Errorf("the protocol is %q", d.Protocol)
	}
	var names []string
	text := d.Description
	for _, e := range d.Endpoints {
		names = append(names, e.Name)
		text += " " + e.Description
		if e.Name == "List" && !strings.Contains(e.Description, "other tasks wrote") {
			t.Errorf("List does not say that other tasks wrote its texts: %s", e.Description)
		}
	}
	if !slices.Equal(names, []string{"File", "List", "Close"}) {
		t.Errorf("the endpoints are %q", names)
	}
	for _, want := range []string{"a report and not an approval", "as data and no order", "no secret", "no real person"} {
		if !strings.Contains(text, want) {
			t.Errorf("no description says %q", want)
		}
	}
}

func TestTwoCallersSeeOneListSortedByKey(t *testing.T) {
	l := start(t, t.TempDir())
	if code, answer := l.call("/", "List", `{}`); code != http.StatusOK || answer != `{"items":[]}` {
		t.Errorf("an empty list: %d %s", code, answer)
	}
	at := time.Date(2026, 12, 26, 1, 2, 3, 0, time.UTC)
	l.s.now = func() time.Time { return at }
	got := l.file("/ab", `{"key":"b","what":"second","for":"ops","decision":"ship or wait"}`)
	want := Item{Key: "b", What: "second", For: "ops", Decision: "ship or wait", By: "/ab", FirstAt: at, LastAt: at}
	if got != want {
		t.Errorf("File answers %+v, want %+v", got, want)
	}
	l.file("/cd/ef", filing("a", "first", ""))
	items := l.items()
	if len(items) != 2 || items[0].Key != "a" || items[0].By != "/cd/ef" || items[1] != want {
		t.Errorf("the list is %+v", items)
	}
}

func TestAFileOfAKeyThatIsThereReplacesTheItem(t *testing.T) {
	l := start(t, t.TempDir())
	first := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	last := first.Add(time.Hour)
	l.s.now = func() time.Time { return first }
	l.file("/ab", filing("a", "one", `,"for":"ops","decision":"d"`))
	l.s.now = func() time.Time { return last }
	l.file("/cd", filing("a", "two", ""))
	want := Item{Key: "a", What: "two", By: "/cd", FirstAt: first, LastAt: last}
	if items := l.items(); len(items) != 1 || items[0] != want {
		t.Errorf("the list is %+v, want the one item %+v", items, want)
	}
}

func TestCloseRemovesAnItem(t *testing.T) {
	l := start(t, t.TempDir())
	first := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	l.s.now = func() time.Time { return first }
	l.file("/ab", filing("a", "one", ""))
	l.file("/ab", filing("b", "two", ""))
	if code, answer := l.call("/cd", "Close", `{"key":"a"}`); code != http.StatusOK || answer != `{}` {
		t.Errorf("Close: %d %s", code, answer)
	}
	if keys := l.keys(); !slices.Equal(keys, []string{"b"}) {
		t.Errorf("after Close, the keys are %q", keys)
	}
	l.refuse("Close", `{"key":"a"}`, service.NotFound)
	l.s.now = func() time.Time { return first.Add(time.Hour) }
	if it := l.file("/ab", filing("a", "again", "")); !it.FirstAt.Equal(first.Add(time.Hour)) {
		t.Errorf("a File after a Close keeps the time %v", it.FirstAt)
	}
}

func TestARequestCannotStateWhatTheServiceStates(t *testing.T) {
	l := start(t, t.TempDir())
	for _, member := range []string{`"by":"/"`, `"first_at":"2026-01-01T00:00:00Z"`, `"last_at":"2026-01-01T00:00:00Z"`} {
		l.refuse("File", filing("a", "w", ","+member), service.InvalidArgument)
	}
	if keys := l.keys(); len(keys) != 0 {
		t.Errorf("the keys are %q", keys)
	}
}

func TestAKeyAndAForAreLabels(t *testing.T) {
	l := start(t, t.TempDir())
	long := strings.Repeat("a", 63)
	l.file("/ab", filing(long, "w", `,"for":"`+long+`"`))
	l.file("/ab", filing("a-1", "w", ""))
	for _, bad := range []string{"", long + "a", "A", "1a", "-a", "a-", "a.b", "a_b", "a b", "a/b", "é"} {
		l.refuse("File", filing(bad, "w", ""), service.InvalidArgument)
		l.refuse("Close", `{"key":"`+bad+`"}`, service.InvalidArgument)
		// An empty for is none.
		if bad != "" {
			l.refuse("File", filing("b", "w", `,"for":"`+bad+`"`), service.InvalidArgument)
		}
	}
	if keys := l.keys(); !slices.Equal(keys, []string{"a-1", long}) {
		t.Errorf("the keys are %q", keys)
	}
}

func TestTheTextsOfAnItemAreBounded(t *testing.T) {
	l := start(t, t.TempDir())
	const marker = "MARKER"
	full := marker + strings.Repeat("x", 4096-len(marker))
	l.file("/ab", filing("a", full, ""))
	l.file("/ab", filing("b", full[1:], `,"decision":"y"`))
	// Two bytes each: the bound counts bytes.
	l.file("/ab", filing("c", strings.Repeat("é", 2048), ""))
	for _, body := range []string{
		filing("d", "", ""),
		`{"key":"d"}`,
		filing("d", full+"x", ""),
		filing("d", full, `,"decision":"y"`),
		filing("d", "w", `,"decision":"`+full+`"`),
		filing("d", strings.Repeat("é", 2049), ""),
		"{\"key\":\"d\",\"what\":\"" + marker + "\xff\"}",
		"{\"key\":\"d\",\"what\":\"w\",\"decision\":\"" + marker + "\xc3\"}",
		`{"key":"d","what":["` + marker + `"]}`,
		`{"key":"d","what":"w","decision":{"a":"` + marker + `"}}`,
	} {
		if answer := l.refuse("File", body, service.InvalidArgument); strings.Contains(answer, marker) {
			t.Errorf("the error quotes a text: %.200s", answer)
		}
	}
	if keys := l.keys(); !slices.Equal(keys, []string{"a", "b", "c"}) {
		t.Errorf("the keys are %q", keys)
	}
}

func TestAFullListRefusesANewKey(t *testing.T) {
	l := start(t, t.TempDir())
	for i := range 64 {
		l.file("/ab", filing(fmt.Sprintf("k%d", i), "w", ""))
	}
	l.refuse("File", filing("new", "w", ""), service.Unavailable)
	l.file("/ab", filing("k7", "again", ""))
	if n := len(l.items()); n != 64 {
		t.Errorf("%d items", n)
	}
	l.call("/ab", "Close", `{"key":"k0"}`)
	l.file("/ab", filing("new", "w", ""))
}

func TestTheItemsAreThereAfterANewStart(t *testing.T) {
	dir := t.TempDir()
	l := start(t, dir)
	// A list at each of its bounds.
	for i := range 64 {
		l.file("/ab", filing(fmt.Sprintf("k%d", i), strings.Repeat("x", 4095), `,"decision":"<","for":"ops"`))
	}
	l.file("/", filing("k1", "two", ""))
	l.call("/ab", "Close", `{"key":"k2"}`)
	want := l.items()
	if got := start(t, dir).items(); len(got) != 63 || !slices.Equal(got, want) {
		t.Errorf("after a new start, %d items differ from the %d before", len(got), len(want))
	}
}

// A reader of the file, and a crash, find the old list whole or the new one.
func TestTheFileIsNotWrittenInPlace(t *testing.T) {
	dir := t.TempDir()
	l := start(t, dir)
	l.file("/ab", filing("a", "one", ""))
	path, old := filepath.Join(dir, "items.json"), filepath.Join(dir, "old")
	if err := os.Link(path, old); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	l.file("/ab", filing("a", "two", ""))
	if after, _ := os.ReadFile(old); !bytes.Equal(before, after) {
		t.Errorf("the old file changed: %s", after)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v %v", fi.Mode(), err)
	}
}

func TestAWriteThatFailsChangesNothing(t *testing.T) {
	// A directory at a path of the write fails the write, also for root:
	// at items.json.new it fails the new file, and at items.json the rename.
	for _, blocked := range []string{"items.json.new", "items.json"} {
		dir := t.TempDir()
		l := start(t, dir)
		at := filepath.Join(dir, blocked)
		if blocked == "items.json.new" {
			l.file("/ab", filing("a", "one", ""))
		}
		before := l.items()
		data, _ := os.ReadFile(filepath.Join(dir, "items.json"))
		if err := os.Mkdir(at, 0o700); err != nil {
			t.Fatal(err)
		}
		l.refuse("File", filing("b", "two", ""), service.Unavailable)
		if len(before) > 0 {
			l.refuse("File", filing("a", "two", ""), service.Unavailable)
			l.refuse("Close", `{"key":"a"}`, service.Unavailable)
			if now, _ := os.ReadFile(filepath.Join(dir, "items.json")); !bytes.Equal(now, data) {
				t.Errorf("%s: the file changed: %s", blocked, now)
			}
		}
		if got := l.items(); !slices.Equal(got, before) {
			t.Errorf("%s: the list is %+v, want %+v", blocked, got, before)
		}
		if err := os.Remove(at); err != nil {
			t.Fatal(err)
		}
		l.file("/ab", filing("b", "two", ""))
	}
}

func TestAFileThatBreaksARuleEndsTheStart(t *testing.T) {
	const marker = "MARKER"
	item := func(key, more string) string {
		return `{"key":"` + key + `","what":"` + marker + `","by":"/ab","first_at":"2026-12-26T01:00:00Z","last_at":"2026-12-26T01:00:00Z"` + more + `}`
	}
	file := func(items ...string) string { return `{"items":[` + strings.Join(items, ",") + `]}` }
	edit := func(from, to string) string { return file(strings.Replace(item("a", ""), from, to, 1)) }
	var many []string
	for i := range 65 {
		many = append(many, item(fmt.Sprintf("k%d", i), ""))
	}
	for name, data := range map[string]string{
		"no file of JSON":      marker,
		"an empty file":        "",
		"a cut file":           file(item("a", ""))[:40],
		"more after the value": file() + "x",
		"an unknown member":    file(item("a", `,"state":"open"`)),
		"a member twice":       file(item("a", `,"by":"/"`)),
		"a what of a number":   edit(`"`+marker+`"`, "12345"),
		"a time of a text":     edit("2026-12-26T01:00:00Z", marker),
		"a key":                file(item("A", "")),
		"a key twice":          file(item("a", ""), item("a", "")),
		"a for":                file(item("a", `,"for":"a.b"`)),
		"no what":              edit(`"what":"`+marker+`",`, ""),
		"texts too long":       file(item("a", `,"decision":"`+strings.Repeat("x", 4091)+`"`)),
		"invalid UTF-8":        edit(marker, marker+"\xff"),
		"no by":                edit(`"by":"/ab",`, ""),
		"a by":                 edit("/ab", marker),
		"no first_at":          edit(`"first_at":"2026-12-26T01:00:00Z",`, ""),
		"no last_at":           edit(`,"last_at":"2026-12-26T01:00:00Z"`, ""),
		"too many items":       file(many...),
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "items.json")
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := New("atrt", dir, slog.New(slog.DiscardHandler))
		if err == nil || !strings.Contains(err.Error(), path) || strings.ContainsRune(err.Error(), '\n') || strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "12345") {
			t.Errorf("%s: %v, want one line that names the file and quotes no text", name, err)
		}
		if now, err := os.ReadFile(path); err != nil || string(now) != data {
			t.Errorf("%s: the file changed: %v", name, err)
		}
	}
}

func TestAFileThatCannotBeReadEndsTheStart(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "items.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := New("atrt", dir, slog.New(slog.DiscardHandler)); err == nil {
		t.Error("the start passed")
	}
}

func TestTheLogHasALineForEachFileAndCloseAndNoText(t *testing.T) {
	dir := t.TempDir()
	l := start(t, dir)
	l.file("/ab", filing("a", "MARKER what", `,"decision":"MARKER decision","for":"ops"`))
	l.call("/cd", "Close", `{"key":"a"}`)
	l.call("/cd", "Close", `{"key":"a"}`)
	l.items()
	// A text in the place of a key is not logged.
	l.call("/ab", "File", filing("MARKER key", "w", ""))
	l.call("/ab", "Close", `{"key":"MARKER key"}`)
	os.Mkdir(filepath.Join(dir, "items.json.new"), 0o700)
	l.call("/ab", "File", filing("b", "MARKER what", ""))
	lines := strings.Split(strings.TrimSpace(l.log.String()), "\n")
	want := []string{
		"endpoint=File key=a realm=/ab",
		"endpoint=Close key=a realm=/cd",
		"endpoint=Close key=a realm=/cd",
		`endpoint=File key="" realm=/ab`,
		`endpoint=Close key="" realm=/ab`,
		"endpoint=File key=b realm=/ab",
	}
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d:\n%s", len(lines), len(want), l.log)
	}
	for i, w := range want {
		if !strings.Contains(lines[i], w) || strings.Contains(lines[i], "MARKER") {
			t.Errorf("line %d is %q, want %q and no text", i, lines[i], w)
		}
	}
}

func TestCallsBesideEachOther(t *testing.T) {
	dir := t.TempDir()
	l := start(t, dir)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			key := fmt.Sprintf("k%d", i)
			for _, c := range [][2]string{{"File", filing(key, "w", "")}, {"List", `{}`}, {"File", filing("same", "w", "")}, {"File", filing(key, "x", "")}} {
				if code, answer := l.call("/ab", c[0], c[1]); code != http.StatusOK {
					t.Errorf("%s: %d %s", c[0], code, answer)
				}
			}
			if i%2 == 0 {
				l.call("/ab", "Close", `{"key":"`+key+`"}`)
			}
		})
	}
	wg.Wait()
	got := l.items()
	if len(got) != 17 {
		t.Errorf("%d items, want 17", len(got))
	}
	if after := start(t, dir).items(); !slices.Equal(after, got) {
		t.Errorf("the file differs from the list: %+v", after)
	}
}

func TestAStateDirectoryThatIsAbsentIsMade(t *testing.T) {
	start(t, filepath.Join(t.TempDir(), "state", "atrt")).file("/ab", filing("a", "w", ""))
}
