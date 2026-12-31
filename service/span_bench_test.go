package service_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// The variables that make this test binary the server of
// BenchmarkACallOfAServerWithARealm.
const (
	benchSocketVar = "SEALAB_BENCH_SOCKET"
	benchRealmVar  = "SEALAB_BENCH_REALM"
)

// TestServeForTheBenchmark is the server of BenchmarkACallOfAServerWithARealm,
// in a process of its own, so that its processor time is apart from the
// client's. It writes that time for each line that it reads, and ends at the end
// of its input.
func TestServeForTheBenchmark(t *testing.T) {
	socket := os.Getenv(benchSocketVar)
	if socket == "" {
		t.Skip("BenchmarkACallOfAServerWithARealm starts this")
	}
	service.SetRealmSocket(os.Getenv(benchRealmVar))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		done <- service.ServeAt(ctx, socket, service.NewServer(service.Handler(messages())), "messages")
	}()
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		var u syscall.Rusage
		syscall.Getrusage(syscall.RUSAGE_SELF, &u)
		fmt.Printf("cpu %d\n", u.Utime.Nano()+u.Stime.Nano())
	}
	cancel()
	<-done
}

// lines counts the lines that are written to it.
type lines struct {
	mu sync.Mutex
	n  int
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.n += bytes.Count(p, []byte("\n"))
	return len(p), nil
}

// One call through a server of connect/v1 with a realm, by one caller and by 16
// at once: the round trip, the server's processor time, and the spans, exports
// and lines of its log for each call.
func BenchmarkACallOfAServerWithARealm(b *testing.B) {
	for _, callers := range []int{1, 16} {
		b.Run(fmt.Sprintf("callers=%d", callers), func(b *testing.B) {
			r := newRealm(b, true)
			socket := filepath.Join(connectDir(b), "messages.sock")
			server := exec.Command(os.Args[0], "-test.run=^TestServeForTheBenchmark$")
			server.Env = append(os.Environ(), benchSocketVar+"="+socket, benchRealmVar+"="+r.socket)
			log := &lines{}
			server.Stderr = log
			in, err := server.StdinPipe()
			if err != nil {
				b.Fatal(err)
			}
			out, err := server.StdoutPipe()
			if err != nil {
				b.Fatal(err)
			}
			if err := server.Start(); err != nil {
				b.Fatal(err)
			}
			defer func() {
				in.Close()
				io.Copy(io.Discard, out)
				server.Wait()
			}()
			answers := bufio.NewReader(out)
			cpu := func() (ns int64) {
				io.WriteString(in, "\n")
				line, err := answers.ReadString('\n')
				if _, scan := fmt.Sscanf(line, "cpu %d", &ns); err != nil || scan != nil {
					b.Fatalf("the server answers %q: %v", line, err)
				}
				return ns
			}
			for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
				if _, err := os.Stat(socket); err == nil {
					break
				} else if time.Now().After(end) {
					b.Fatal(err)
				}
			}
			clients := make([]*http.Client, callers)
			for i := range clients {
				clients[i] = servicetest.H2Client(servicetest.Delivered(b, socket, servicetest.Delivery{Caller: "/a", Name: "messages"}))
			}
			call := func(c *http.Client) {
				resp, err := c.Post("http://sealab/Who", "application/json", strings.NewReader("{}"))
				if err != nil {
					b.Error(err)
					return
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			before := cpu()
			var wg sync.WaitGroup
			var spent time.Duration
			var mu sync.Mutex
			b.ResetTimer()
			for i, c := range clients {
				wg.Go(func() {
					var mine time.Duration
					for n := i; n < b.N; n += callers {
						began := time.Now()
						call(c)
						mine += time.Since(began)
					}
					mu.Lock()
					spent += mine
					mu.Unlock()
				})
			}
			wg.Wait()
			b.StopTimer()
			// The spans that wait go before the second reading.
			count := func() (spans, exports int) {
				_, bodies := r.got()
				for _, body := range bodies {
					spans += strings.Count(body, `"kind":2`)
				}
				return spans, len(bodies)
			}
			spans, exports := count()
			for {
				time.Sleep(200 * time.Millisecond)
				n, e := count()
				if n == spans {
					break
				}
				spans, exports = n, e
			}
			after := cpu()
			per := func(v float64) float64 { return v / float64(b.N) }
			b.ReportMetric(per(float64(spent)), "rtt-ns/call")
			b.ReportMetric(per(float64(after-before)), "server-cpu-ns/call")
			b.ReportMetric(per(float64(spans)), "spans/call")
			b.ReportMetric(per(float64(exports)), "exports/call")
			log.mu.Lock()
			b.ReportMetric(per(float64(log.n)), "log-lines/call")
			log.mu.Unlock()
		})
	}
}
