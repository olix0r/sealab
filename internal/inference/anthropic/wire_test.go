package anthropic

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// rawStandIn is a stand-in of the provider that writes its answer on the
// connection itself, so that a test can send bytes that Go's server never
// writes. It reads the head and the body of each request first, and closes
// the connection when answer returns. It returns the stand-in's address.
func rawStandIn(t *testing.T, answer func(c net.Conn, r *http.Request)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() { ln.Close(); wg.Wait() })
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				r, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					return
				}
				io.Copy(io.Discard, r.Body)
				answer(c, r)
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// leak is the text that a faulty stand-in sends where no answer may carry it.
const leak = "LEAK-" + testKey

// childEnv names the test that a child process of the test binary runs.
const childEnv = "SEALAB_INFERENCE_TEST_CHILD"

// TestGoWritesNothingOfTheProviderToStandardError runs a call in a child
// process and reads the child's standard error. The stand-in sends bytes after
// the end of its answer. Go's transport logs such bytes, on a connection that
// it keeps for another request, with the standard logger, which writes to the
// process's standard error and so to the journal.
func TestGoWritesNothingOfTheProviderToStandardError(t *testing.T) {
	if os.Getenv(childEnv) == t.Name() {
		upstream := rawStandIn(t, func(c net.Conn, _ *http.Request) {
			io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}")
			time.Sleep(100 * time.Millisecond)
			io.WriteString(c, "HTTP/1.1 200 OK\r\n"+leak+"\r\n\r\n")
			time.Sleep(time.Second)
		})
		in := start(t, upstream, keyFile(t, testKey, 0o600))
		resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(b) != "{}" {
			t.Fatalf("the answer is %d %q", resp.StatusCode, b)
		}
		time.Sleep(500 * time.Millisecond)
		fmt.Println("the call passed")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	cmd.Env = append(os.Environ(), childEnv+"="+t.Name())
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || !strings.Contains(stdout.String(), "the call passed") {
		t.Fatalf("the child: %v\n%s\n%s", err, stdout.String(), stderr.String())
	}
	if strings.Contains(stderr.String(), "LEAK-") {
		t.Fatalf("the process's standard error holds bytes of the provider: %s", stderr.String())
	}
}

func TestTheAnswerPassesUnchanged(t *testing.T) {
	var sent bytes.Buffer
	rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		for k, v := range r.Header {
			fmt.Fprintf(&b, "%s: %s\n", k, strings.Join(v, ","))
		}
		w.Header().Set("Echo-X-Api-Key", r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(200)
		sent.WriteString(b.String())
		io.WriteString(w, b.String())
	})
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(b, sent.Bytes()) {
		t.Fatalf("the answer is %d %q, want %q", resp.StatusCode, b, sent.String())
	}
	// The service trusts the provider not to send a credential back: an
	// echo of the key passes as the provider sends it.
	if resp.Header.Get("Echo-X-Api-Key") != testKey {
		t.Fatalf("the header that the stand-in sent is %q", resp.Header.Get("Echo-X-Api-Key"))
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if strings.Contains(in.log.String(), testKey) {
		t.Fatalf("the log holds the key: %s", in.log)
	}
}

func TestAnEncodingOfTheAnswerPassesAsTheProviderSendsIt(t *testing.T) {
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	io.WriteString(zw, `{"type":"message"}`)
	zw.Close()
	rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Encoding"] = []string{"identity", "gzip"}
		w.Header().Set("Content-Type", "application/json")
		w.Write(zipped.Bytes())
	})
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(b, zipped.Bytes()) {
		t.Fatalf("the answer is %d %q", resp.StatusCode, b)
	}
	if got := resp.Header.Values("Content-Encoding"); len(got) != 2 || got[0] != "identity" || got[1] != "gzip" {
		t.Fatalf("Content-Encoding is %q", got)
	}
	if got := rec.only(t).header.Values("Accept-Encoding"); len(got) != 1 || got[0] != "identity" {
		t.Fatalf("the stand-in got Accept-Encoding %q, want identity", got)
	}

	// A caller that asks for none gets identity too: without it the
	// provider may compress the answer.
	rec = newRecorder(t, okMessage)
	in = start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	h := clientHeaders()
	h.Del("Accept-Encoding")
	resp = in.call(t, context.Background(), h, strings.NewReader("{}"))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if got := rec.only(t).header.Values("Accept-Encoding"); len(got) != 1 || got[0] != "identity" {
		t.Fatalf("the stand-in got Accept-Encoding %q, want identity", got)
	}
}

func TestAHeaderThatConnectionNamesDoesNotReachTheRealm(t *testing.T) {
	for _, early := range []string{"", "HTTP/1.1 103 Early Hints\r\nLink: </x>\r\n\r\n"} {
		t.Run(fmt.Sprintf("after %d informational answers", strings.Count(early, "HTTP/")), func(t *testing.T) {
			upstream := rawStandIn(t, func(c net.Conn, _ *http.Request) {
				io.WriteString(c, early+"HTTP/1.1 200 OK\r\nConnection: close, X-Private\r\nX-Private: p\r\nX-Kept: k\r\nContent-Length: 2\r\n\r\n{}")
			})
			in := start(t, upstream, keyFile(t, testKey, 0o600))
			resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || string(b) != "{}" {
				t.Fatalf("the answer is %d %q", resp.StatusCode, b)
			}
			if resp.Header.Get("X-Private") != "" || resp.Header.Get("X-Kept") != "k" {
				t.Fatalf("the headers of the answer are %v", resp.Header)
			}
		})
	}
}

// rawCall writes head and then part of a body on a new connection to the
// service, and returns the connection, which the caller closes.
func rawCall(t *testing.T, in *instance, head, part string) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", in.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if _, err := io.WriteString(c, head+part); err != nil {
		t.Fatal(err)
	}
	return c
}

const stalledHead = "POST /main.anthropic/Messages HTTP/1.1\r\nHost: sealab\r\nSealab-Realm: /ab/cd\r\nContent-Length: 100\r\n\r\n"

func TestAnErrorThatLeavesTheBodyUnreadComesAtOnceAndClosesTheConnection(t *testing.T) {
	in := start(t, newRecorder(t, okMessage).srv.URL, keyFile(t, testKey, 0o600))
	must(t, os.Remove(in.key))
	c := rawCall(t, in, stalledHead, "0123456789")
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("no answer while the body stalls: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 500 || !resp.Close || !strings.Contains(string(b), "api_error") {
		t.Fatalf("the answer is %d, close %v, %q", resp.StatusCode, resp.Close, b)
	}
}

func TestAClientThatGoesAwayDuringItsBodyEndsTheCall(t *testing.T) {
	ended := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(ended)
	}))
	defer srv.Close()
	in := start(t, srv.URL, keyFile(t, testKey, 0o600))
	c := rawCall(t, in, stalledHead, "0123456789")
	time.Sleep(100 * time.Millisecond)
	c.Close()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the call to the stand-in did not end")
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if !strings.Contains(in.log.String(), `error="the client went away"`) {
		t.Fatalf("the record is %s", in.log)
	}
}

func TestTheRecordCountsTheServicesOwnErrorAnswer(t *testing.T) {
	in := start(t, newRecorder(t, okMessage).srv.URL, keyFile(t, testKey, 0o600))
	must(t, os.Remove(in.key))
	resp := in.call(t, context.Background(), nil, strings.NewReader("{}"))
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if want := fmt.Sprintf("bytes_down=%d ", len(b)); resp.StatusCode != 500 || !strings.Contains(in.log.String(), want) {
		t.Fatalf("the answer is %d of %d bytes, and the record is %s", resp.StatusCode, len(b), in.log)
	}
}

// The rule of a credential is package inference's, the same for every
// provider. The headers of the provider's format that a client needs must
// pass it, and the headers that carry the provider's credentials must not.
func TestTheRuleOfACredentialKeepsTheHeadersOfTheFormat(t *testing.T) {
	for name, want := range map[string]bool{
		"X-Api-Key":                true,
		"Authorization":            true,
		"Anthropic-Tokens-Used":    false,
		"Anthropic-Version":        false,
		"Anthropic-Beta":           false,
		"X-Claude-Code-Session-Id": false,
		"X-Stainless-Retry-Count":  false,
	} {
		if got := inference.IsCredential(name); got != want {
			t.Errorf("IsCredential(%q) is %v, want %v", name, got, want)
		}
	}
}

func TestABoundOnCallsAtOnceRefusesAtOnce(t *testing.T) {
	arrived := make(chan string, 8)
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		arrived <- r.Header.Get("X-Caller")
		<-release
		okMessage(w, r)
	})
	// A test that fails frees the held calls, so that the stand-in can
	// close.
	t.Cleanup(free)
	key := keyFile(t, testKey, 0o600)
	in := start(t, rec.srv.URL, key, func(c *inference.Config) { c.MaxCalls, c.MaxCallsPerRealm = 4, 2 })
	header := func(realm string) http.Header {
		h := clientHeaders()
		h.Set(service.ScopeHeader, realm)
		h.Set("X-Caller", realm)
		return h
	}
	var held []chan *http.Response
	hold := func(realms ...string) {
		t.Helper()
		for _, realm := range realms {
			ch := make(chan *http.Response, 1)
			held = append(held, ch)
			go func() {
				resp, err := in.do(context.Background(), header(realm), strings.NewReader("{}"))
				if err != nil {
					t.Error(err)
				}
				ch <- resp
			}()
		}
		for range realms {
			select {
			case <-arrived:
			case <-time.After(5 * time.Second):
				t.Fatal("a held call did not reach the stand-in")
			}
		}
	}
	// refused checks that a call of realm gets 429 at once. The key file
	// cannot serve meanwhile, so a 429 shows that the service did not open
	// it.
	refused := func(realm, bound string) {
		t.Helper()
		os.Chmod(key, 0o644)
		defer os.Chmod(key, 0o600)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		resp := in.call(t, ctx, header(realm), strings.NewReader("{}"))
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var e apiError
		json.Unmarshal(b, &e)
		if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "1" || resp.Header.Get("X-Should-Retry") != "true" ||
			e.Type != "error" || e.Error.Type != "rate_limit_error" || !strings.Contains(e.Error.Message, "sealab inference service") || !strings.Contains(e.Error.Message, bound) {
			t.Fatalf("the answer to %s is %d %v %s", realm, resp.StatusCode, resp.Header, b)
		}
		select {
		case who := <-arrived:
			t.Fatalf("the refused call of %s reached the stand-in", who)
		default:
		}
	}
	hold("/ab", "/ab")
	refused("/ab", "2 calls at once for the caller's realm")
	// The count is by the exact realm path.
	hold("/ab/cd", "/ef")
	refused("/gh", "4 calls at once for this service")
	free()
	for _, ch := range held {
		resp := <-ch
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("a held call got %d", resp.StatusCode)
		}
	}
	// The ended calls count no more.
	resp := in.call(t, context.Background(), header("/ab"), strings.NewReader("{}"))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("a call after the others got %d", resp.StatusCode)
	}
	waitFor(t, func() bool { return strings.Count(in.log.String(), "msg=call") == 7 })
	log := in.log.String()
	for _, want := range []string{
		`realm=/ab status=429`, `error="the bound of 2 calls at once for the caller's realm is reached"`,
		`realm=/gh status=429`, `error="the bound of 4 calls at once for this service is reached"`,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %s: %s", want, log)
		}
	}
}
