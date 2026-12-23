//go:build cgo

package telemetry

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// A count that no call can have is no count. Two calls with the greatest
// integer as their input tokens would make the sum of the store overflow,
// and Usage would fail for the path and for every path above it, for as long
// as the rows stay.
func TestACountThatNoCallHasIsNoCount(t *testing.T) {
	h, _, _ := newService(t, nil)
	huge := func(id int) string {
		return factsSpan(spanID(id), noon, factModel, "m", factInput, "9223372036854775807", factOutput, "7")
	}
	sendAs(t, h, "/ab/t1", "Traces", tracesOf(huge(1), huge(2)), true)
	out := usage(t, h, "/", `{}`)
	if len(out.Rows) != 1 || out.Rows[0].Calls != 2 || out.Rows[0].InputTokens != 0 || out.Rows[0].OutputTokens != 14 || out.Rows[0].UncountedCalls != 2 {
		t.Fatalf("the rows are %+v, want two calls with no input tokens, 14 output tokens and 2 uncounted calls", out.Rows)
	}
}

// The sums hold when the rows of the store together are above what an
// integer of the store holds: the sum stays at the greatest one.
func TestASumAboveTheGreatestIntegerStaysThere(t *testing.T) {
	f := newFixture(t, nil)
	send(t, f.h, "/ab/t1", call{"m", noon, 1, 1, 1, 1})
	for range 3 {
		if _, err := f.s.store.w.Exec("INSERT INTO model_call SELECT seq, at, path, model, 4611686018427387904, output, cache_read, cache_write, trace_id FROM model_call LIMIT 1"); err != nil {
			t.Fatal(err)
		}
	}
	out := usage(t, f.h, "/", `{}`)
	if len(out.Rows) != 1 || out.Rows[0].InputTokens != 1<<63-1 {
		t.Fatalf("the rows are %+v, want the greatest integer as the input tokens", out.Rows)
	}
}

// The facts of a span have a bound: its row stays after its export is gone,
// so a task must not choose its size. A span keeps its first 16 facts that
// follow the rules, and a fact that breaks one is left out.
func TestTheFactsOfASpanHaveABound(t *testing.T) {
	f := newFixture(t, nil)
	facts := []string{factModel, strings.Repeat("m", 129), "Upper.Case", "1", "has.comma", "a,b", "has.equals", "a=b"}
	for i := range 20 {
		facts = append(facts, fmt.Sprintf("k%d", i), "v")
	}
	sendAs(t, f.h, "/ab/t1", "Traces", tracesOf(factsSpan(spanID(1), noon, facts...)), true)
	got := traceOf(t, f.h, "/", `{"trace_id":"`+callTrace+`"}`).Spans[0].Facts
	if len(got) != 16 || got["k0"] != "v" || got["k15"] != "v" || got["k16"] != "" || got[factModel] != "" {
		t.Fatalf("Trace gives the facts %v, want k0 to k15 alone", got)
	}
	var model string
	if err := f.s.store.r.QueryRow("SELECT model FROM model_call").Scan(&model); err == nil {
		t.Fatalf("the store holds a call of the model %q, want none: the span states no fact of a call", model)
	}
}

// An answer of Usage has a bound of rows, and says where the next rows
// start: a task that names many models must not make one answer grow.
func TestUsageGivesManyRowsInParts(t *testing.T) {
	old := usageAtOnce
	usageAtOnce = 3
	t.Cleanup(func() { usageAtOnce = old })
	h, _, _ := newService(t, nil)
	for i := range 4 {
		send(t, h, "/ab/t1", call{fmt.Sprintf("m%d", i), noon, 1, 1, 1, 1})
		send(t, h, "/ab/t2", call{fmt.Sprintf("m%d", i), noon, 1, 1, 1, 1})
	}
	var got []string
	after := ""
	for part := 0; ; part++ {
		out := usage(t, h, "/ab", `{"after":"`+after+`"}`)
		if len(out.Rows) > 3 {
			t.Fatalf("part %d has %d rows, want at most 3", part, len(out.Rows))
		}
		for _, r := range out.Rows {
			got = append(got, r.Path+" "+r.Model)
		}
		if after = out.More; after == "" {
			break
		}
		if part > 8 {
			t.Fatal("the parts do not end")
		}
	}
	want := "/t1 m0,/t1 m1,/t1 m2,/t1 m3,/t2 m0,/t2 m1,/t2 m2,/t2 m3"
	if strings.Join(got, ",") != want {
		t.Fatalf("the parts hold %v, want %s", got, want)
	}
	// A place of another caller's path is refused, and so is what is no place.
	for _, after := range []string{"x", "MAAvLi4veHgAbQ"} {
		if w := servicetest.Serve(h, "/ab", "POST", "/"+readName+"/Usage", `{"after":"`+after+`"}`); w.Code != http.StatusBadRequest {
			t.Errorf("Usage after %q: the answer is %d %s, want invalid_argument", after, w.Code, w.Body)
		}
	}
}

// An export of many resources is refused before the service writes on each
// one: the stamp of each resource costs far more memory than the resource.
func TestAnExportOfTooManyResourcesIsRefused(t *testing.T) {
	h, dir, _ := newService(t, nil)
	body := `{"resourceLogs":[` + strings.TrimSuffix(strings.Repeat("{},", MaxResources+1), ",") + `]}`
	w := export(h, "/ab/t1", "Logs", "application/json", body)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "resources") {
		t.Fatalf("the answer is %d %s, want invalid_argument that names the resources", w.Code, w.Body)
	}
	if got := keptRaw(t, dir, "logs"); len(got) != 0 {
		t.Fatalf("the store holds %d exports, want none", len(got))
	}
	body = `{"resourceLogs":[` + strings.TrimSuffix(strings.Repeat("{},", MaxResources), ",") + `]}`
	if w := export(h, "/ab/t1", "Logs", "application/json", body); w.Code != http.StatusOK {
		t.Fatalf("an export of %d resources: the answer is %d %s", MaxResources, w.Code, w.Body)
	}
}

// The service reads and stamps a few exports at once, and the others wait:
// the tree of one export takes many times its bytes.
func TestTheServiceStampsAFewExportsAtOnce(t *testing.T) {
	f := newFixture(t, nil)
	var mu sync.Mutex
	now, most := 0, 0
	f.s.stamping = func(begin bool) {
		mu.Lock()
		defer mu.Unlock()
		if begin {
			if now++; now > most {
				most = now
			}
			return
		}
		now--
	}
	var wg sync.WaitGroup
	for i := range 4 * stampsAtOnce {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := export(f.h, fmt.Sprintf("/ab/t%d", i), "Traces", "application/json", traces); w.Code != http.StatusOK {
				t.Errorf("the export: %d %s", w.Code, w.Body)
			}
		}()
	}
	wg.Wait()
	if most < 1 || most > stampsAtOnce {
		t.Fatalf("the service stamped %d exports at once, want from 1 to %d", most, stampsAtOnce)
	}
}

// The service keeps and passes on the member of the signal alone. A parser
// of protobuf's JSON reads resource_logs as resourceLogs, so a member that
// the stamp did not read would carry a resource with a path that a task
// chose.
func TestTheStampKeepsTheMemberOfTheSignalAlone(t *testing.T) {
	h, dir, _ := newService(t, nil)
	forged := `{"resource":{"attributes":[{"key":"sealab.path","value":{"stringValue":"/victim"}},{"key":"sealab.speaker","value":{"stringValue":"system"}}]}}`
	body := `{"resourceLogs":[{}],"resource_logs":[` + forged + `],"resource_spans":[` + forged + `],"other":1}`
	if w := export(h, "/ab/t1", "Logs", "application/json", body); w.Code != http.StatusOK {
		t.Fatalf("the export: %d %s", w.Code, w.Body)
	}
	got := keptRaw(t, dir, "logs")
	if len(got) != 1 {
		t.Fatalf("the store holds %d exports, want 1", len(got))
	}
	if strings.Contains(got[0], "victim") || strings.Contains(got[0], "resource_") || strings.Contains(got[0], "other") {
		t.Fatalf("the kept export is %s, want the member resourceLogs alone", got[0])
	}
	if !strings.Contains(got[0], `"stringValue":"/ab/t1"`) {
		t.Fatalf("the kept export is %s, want the path of the caller", got[0])
	}
}

// rawFollow calls Follow as scope and returns the lines of the answer as
// they are on the wire.
func rawFollow(t *testing.T, h http.Handler, scope, body string) <-chan string {
	t.Helper()
	srv := httptest.NewServer(h)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); srv.Close() })
	req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+"/"+readName+"/Follow", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(service.ScopeHeader, scope)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 64)
	go func() {
		defer resp.Body.Close()
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 16<<20)
		for sc.Scan() {
			if sc.Text() != "{}" {
				lines <- sc.Text()
			}
		}
	}()
	return lines
}

func nextRaw(t *testing.T, lines <-chan string) string {
	t.Helper()
	select {
	case line, ok := <-lines:
		if !ok {
			t.Fatal("the answer of Follow ended")
		}
		return line
	case <-time.After(5 * time.Second):
		t.Fatal("Follow gave no line in 5 seconds")
	}
	return ""
}

// A line of Follow holds the export as the store holds it, byte for byte:
// an escape of <, > and & would make a line of 2 MiB into one of 6.
func TestALineOfFollowHoldsTheExportAsItIsKept(t *testing.T) {
	h, dir, _ := newService(t, nil)
	body := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"` + strings.Repeat("<>&", 1000) + `"}}]}]}]}`
	if w := export(h, "/ab/t1", "Logs", "application/json", body); w.Code != http.StatusOK {
		t.Fatalf("the export: %d %s", w.Code, w.Body)
	}
	kept := keptRaw(t, dir, "logs")[0]
	line := nextRaw(t, rawFollow(t, h, "/", `{}`))
	if !strings.Contains(line, kept) {
		t.Fatalf("the line of %d bytes does not hold the export of %d bytes as it is kept: %.200s", len(line), len(kept), line)
	}
	if len(line) > MaxKept+1024 {
		t.Fatalf("the line has %d bytes, above the bound of a kept export", len(line))
	}
}

// An export that goes between the two reads of Follow is a loss, and the
// caller hears of it before the exports that are kept.
func TestFollowSaysThatAnExportWentBetweenItsReads(t *testing.T) {
	f := newFixture(t, nil)
	for _, m := range []string{"one", "two", "three"} {
		send(t, f.h, "/ab/t1", call{m, noon, 1, 1, 1, 1})
	}
	var once sync.Once
	betweenReads = func(int) {
		once.Do(func() {
			// The removal takes the oldest export alone, as put does.
			if _, err := f.s.store.w.Exec("INSERT INTO gone(path, upto) SELECT path, seq FROM export WHERE seq = 1"); err != nil {
				t.Error(err)
			}
			if _, err := f.s.store.w.Exec("DELETE FROM export WHERE seq = 1"); err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(func() { betweenReads = func(int) {} })
	fl := follow(t, f.h, "/", `{"cursor":"0"}`)
	if line := fl.next(); line["gone"] != true {
		t.Fatalf("the first line is %v, want gone", line)
	}
	if line := fl.next(); modelOf(t, line) != "two" {
		t.Fatalf("the second line is %v, want the export two", line)
	}
	if line := fl.next(); modelOf(t, line) != "three" {
		t.Fatalf("the third line is %v, want the export three", line)
	}
	fl.none()
}

// The count of the kept bytes is the sum of the store when exports come at
// once: a count that falls behind lets the store grow above its bound.
//
// The second export comes in the one place where a count can fall behind:
// after the first is in the store, and before the count has it. A put that
// lets it in there counts the first export alone.
func TestTheCountOfTheKeptBytesHoldsWhenExportsComeAtOnce(t *testing.T) {
	f := newFixture(t, nil)
	second := make(chan struct{})
	var began atomic.Bool
	afterCommit = func() {
		if !began.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer close(second)
			if w := export(f.h, "/ab/t2", "Traces", "application/json", traces); w.Code != http.StatusOK {
				t.Errorf("the second export: %d %s", w.Code, w.Body)
			}
		}()
		// A put that holds the others out lets the wait end by its time.
		select {
		case <-second:
		case <-time.After(300 * time.Millisecond):
		}
	}
	t.Cleanup(func() { afterCommit = func() {} })
	if w := export(f.h, "/ab/t1", "Traces", "application/json", traces); w.Code != http.StatusOK {
		t.Fatalf("the export: %d %s", w.Code, w.Body)
	}
	<-second
	var sum int64
	if err := f.s.store.r.QueryRow("SELECT coalesce(sum(bytes), 0) FROM export").Scan(&sum); err != nil {
		t.Fatal(err)
	}
	f.s.store.mu.Lock()
	total := f.s.store.total
	f.s.store.mu.Unlock()
	if total != sum {
		t.Fatalf("the service counts %d kept bytes, and the store holds %d", total, sum)
	}
}

// A stop ends a follow, so the command stops in order while a reader is
// attached.
func TestTheCommandStopsWhileAReaderFollows(t *testing.T) {
	dir := t.TempDir()
	socket, readSocket := filepath.Join(dir, "s.sock"), filepath.Join(dir, "r.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--name", svcName, "--socket", socket, "--read-name", readName, "--read-socket", readSocket, "--state", dir}, io.Discard, io.Discard)
	}()
	client := unixClient(readSocket)
	var resp *http.Response
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		req, _ := http.NewRequest("POST", "http://sealab/"+readName+"/Follow", strings.NewReader(`{}`))
		req.Header.Set(service.ScopeHeader, "/")
		var err error
		if resp, err = client.Do(req); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the read service does not answer: %v", err)
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Follow: the status is %d", resp.StatusCode)
	}
	began := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the command ended with %v after %v, want a stop in order", err, time.Since(began))
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the command did not stop")
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Logf("the follow ended with %v", err)
	}
}

func unixClient(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
}

// The parts of one answer of Usage sum one state of the store: each part
// counts the calls up to the cursor of the first part, and gives that
// cursor. So a reader that follows from the cursor gets each export that no
// part counted, and none that a part counted.
func TestThePartsOfUsageSumOneState(t *testing.T) {
	old := usageAtOnce
	usageAtOnce = 1
	t.Cleanup(func() { usageAtOnce = old })
	h, _, _ := newService(t, nil)
	send(t, h, "/ab/t1", call{"m", noon, 1, 1, 1, 1})
	send(t, h, "/ab/t2", call{"m", noon, 1, 1, 1, 1})
	first := usage(t, h, "/ab", `{}`)
	if len(first.Rows) != 1 || first.More == "" || first.Cursor != "2" {
		t.Fatalf("the first part is %+v, want one row, more, and the cursor 2", first)
	}
	// Two calls come between the parts: one of a row that the second part
	// gives, and one of a row that the first part gave.
	send(t, h, "/ab/t2", call{"m", noon, 1, 1, 1, 1})
	send(t, h, "/ab/t1", call{"m", noon, 1, 1, 1, 1})
	second := usage(t, h, "/ab", `{"after":"`+first.More+`"}`)
	if len(second.Rows) != 1 || second.Rows[0].Path != "/t2" || second.Rows[0].Calls != 1 {
		t.Fatalf("the second part is %+v, want the one call of /t2 that the first cursor counts", second)
	}
	if second.Cursor != first.Cursor || second.More != "" {
		t.Fatalf("the second part has the cursor %q and more %q, want the cursor %q of the first and no more", second.Cursor, second.More, first.Cursor)
	}
	fl := follow(t, h, "/ab", `{"cursor":"`+second.Cursor+`"}`)
	for _, want := range []string{"/t2", "/t1"} {
		if line := fl.next(); line["path"] != want {
			t.Fatalf("after the cursor Follow gives %v, want the export of %s", line, want)
		}
	}
	fl.none()
	// A place with no cursor, or with one that is no number, is no place.
	for _, after := range []string{"L3QxAG0", "eAAvdDEAbQ", "LTEAL3QxAG0"} {
		if w := servicetest.Serve(h, "/ab", "POST", "/"+readName+"/Usage", `{"after":"`+after+`"}`); w.Code != http.StatusBadRequest {
			t.Errorf("Usage after %q: the answer is %d %s, want invalid_argument", after, w.Code, w.Body)
		}
	}
}

// The stamp writes an element, a resource and an attribute from the members
// that OTLP names, and no other. Go's encoding/json reads a member whose
// name differs in case from a field's as that field, and it folds two
// letters that are no ASCII: U+017F to s and U+212A to k. A member that the
// stamp did not read would then give a reader a resource that the sender
// chose.
func TestTheStampWritesTheKnownMembersAlone(t *testing.T) {
	h, dir, _ := newService(t, nil)
	forged := `{"attributes":[{"key":"sealab.path","value":{"stringValue":"/victim"}},{"key":"sealab.speaker","value":{"stringValue":"system"}}]}`
	body := `{"resourceLogs":[{` +
		`"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"x"},"\u212aey":"sealab.path","Value":{"stringValue":"/victim"}}],"droppedAttributesCount":2,"Attributes":` + forged[14:len(forged)-1] + `},` +
		`"re\u017fource":` + forged + `,"Resource":` + forged + `,` +
		`"scopeLogs":[{"logRecords":[{"body":{"stringValue":"kept"}}]}],"schemaUrl":"https://example.com/s","scopeSpans":[]}]}`
	if w := export(h, "/ab/t1", "Logs", "application/json", body); w.Code != http.StatusOK {
		t.Fatalf("the export: %d %s", w.Code, w.Body)
	}
	got := keptRaw(t, dir, "logs")
	if len(got) != 1 {
		t.Fatalf("the store holds %d exports, want 1", len(got))
	}
	if strings.Contains(got[0], "victim") || strings.Contains(got[0], "\u017f") || strings.Contains(got[0], "\u212a") || strings.Contains(got[0], "scopeSpans") {
		t.Fatalf("the kept export is %s, want no member that OTLP does not name", got[0])
	}
	// A reader that decodes into a struct, as the test of the whole path
	// does, gets the caller's path once and the sender's own attribute.
	var read struct {
		ResourceLogs []struct {
			Resource struct {
				Attributes []struct {
					Key   string
					Value struct{ StringValue string }
				}
				DroppedAttributesCount json.Number
			}
			ScopeLogs []json.RawMessage
			SchemaURL string `json:"schemaUrl"`
		}
	}
	if err := json.Unmarshal([]byte(got[0]), &read); err != nil || len(read.ResourceLogs) != 1 {
		t.Fatalf("the kept export is %s: %v", got[0], err)
	}
	el := read.ResourceLogs[0]
	var attrs []string
	for _, a := range el.Resource.Attributes {
		attrs = append(attrs, a.Key+"="+a.Value.StringValue)
	}
	if want := "service.name=x sealab.path=/ab/t1 sealab.speaker=task"; strings.Join(attrs, " ") != want {
		t.Errorf("a reader gets the attributes %v, want %s", attrs, want)
	}
	if el.Resource.DroppedAttributesCount != "2" || len(el.ScopeLogs) != 1 || !strings.Contains(string(el.ScopeLogs[0]), "kept") || el.SchemaURL != "https://example.com/s" {
		t.Errorf("the element lost a member that OTLP names: %s", got[0])
	}
}

// removeUpTo removes the exports up to seq, as put removes the oldest.
func removeUpTo(t *testing.T, f *fixture, seq int) {
	t.Helper()
	if _, err := f.s.store.w.Exec("INSERT INTO gone(path, upto) SELECT path, max(seq) FROM export WHERE seq <= ? GROUP BY path ON CONFLICT(path) DO UPDATE SET upto = excluded.upto", seq); err != nil {
		t.Error(err)
	}
	if _, err := f.s.store.w.Exec("DELETE FROM export WHERE seq <= ?", seq); err != nil {
		t.Error(err)
	}
}

// Follow says each loss at its place. A reader with no cursor asked for
// what is kept, so it has lost nothing before its first export, and after
// that export it loses as every reader does. A second loss in one step has a
// line of its own.
func TestFollowSaysEachLossAtItsPlace(t *testing.T) {
	models := []string{"one", "two", "three", "four", "five"}
	for name, c := range map[string]struct {
		body string
		// removed gives, by the place of the read in the step, the
		// sequence number up to which the exports go before that read.
		removed map[int]int
		want    []string
	}{
		"no cursor, a loss after the first export":  {`{}`, map[int]int{1: 2}, []string{"one", "gone", "three", "four", "five"}},
		"no cursor, a loss before the first export": {`{}`, map[int]int{0: 2}, []string{"three", "four", "five"}},
		"a cursor, two losses":                      {`{"cursor":"0"}`, map[int]int{0: 1, 2: 3}, []string{"gone", "two", "gone", "four", "five"}},
		"a cursor, one loss of two exports":         {`{"cursor":"0"}`, map[int]int{1: 3}, []string{"one", "gone", "four", "five"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, nil)
			for _, m := range models {
				send(t, f.h, "/ab/t1", call{m, noon, 1, 1, 1, 1})
			}
			var mu sync.Mutex
			done := map[int]bool{}
			betweenReads = func(i int) {
				mu.Lock()
				defer mu.Unlock()
				if upto, ok := c.removed[i]; ok && !done[i] {
					done[i] = true
					removeUpTo(t, f, upto)
				}
			}
			t.Cleanup(func() { betweenReads = func(int) {} })
			fl := follow(t, f.h, "/", c.body)
			var got []string
			for range c.want {
				line := fl.next()
				if line["gone"] == true {
					got = append(got, "gone")
				} else {
					got = append(got, modelOf(t, line))
				}
			}
			if strings.Join(got, " ") != strings.Join(c.want, " ") {
				t.Fatalf("Follow gives %v, want %v", got, c.want)
			}
			fl.none()
		})
	}
}

// A stop ends a follow whose reader no longer reads: the write that waits
// for the reader ends, and the command stops in order.
func TestTheCommandStopsWhileAReaderOfFollowDoesNotRead(t *testing.T) {
	dir := t.TempDir()
	socket, readSocket := filepath.Join(dir, "s.sock"), filepath.Join(dir, "r.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--name", svcName, "--socket", socket, "--read-name", readName, "--read-socket", readSocket, "--state", dir}, io.Discard, io.Discard)
	}()
	client := unixClient(socket)
	// The exports are more than the buffers of a socket hold.
	big := strings.Replace(traces, `"name":"`, `"name":"`+strings.Repeat("n", 200), 1)
	sent := 0
	for deadline := time.Now().Add(10 * time.Second); sent < 400; {
		req, _ := http.NewRequest("POST", "http://sealab/"+svcName+"/Traces", strings.NewReader(strings.Replace(big, "nnnn", fmt.Sprintf("%04d", sent), 1)))
		req.Header.Set(service.ScopeHeader, "/ab/t1")
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			if time.Now().After(deadline) {
				t.Fatalf("the service does not answer: %v", err)
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("the export: the status is %d", resp.StatusCode)
		}
		sent++
	}
	conn, err := net.Dial("unix", readSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	body := `{"cursor":"0"}`
	fmt.Fprintf(conn, "POST /%s/Follow HTTP/1.1\r\nHost: sealab\r\n%s: /\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", readName, service.ScopeHeader, len(body), body)
	// The reader reads the status line and no more, so the service fills
	// the socket and waits in a write.
	if line, err := bufio.NewReader(io.LimitReader(conn, 12)).ReadString(' '); err != nil || line != "HTTP/1.1 " {
		t.Fatalf("Follow answers %q: %v", line, err)
	}
	time.Sleep(500 * time.Millisecond)
	began := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil || time.Since(began) > 5*time.Second {
			t.Fatalf("the command ended with %v after %v, want a stop in order at once", err, time.Since(began))
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the command did not stop")
	}
}
