package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/service"
)

// The sizes of the workloads.
const (
	hashBytes   = 1 << 30
	syscallN    = 1_000_000
	processN    = 200
	streamBytes = 512 << 20
	connN       = 2000
	rttN        = 1000
	openN       = 100
	countFor    = 10 * time.Second
)

// pinnedVar says that this process already asked for its processors.
const pinnedVar = "BENCH_PINNED"

// pin restricts this process and its children to cpus. The affinity is that of
// a thread, so the program sets it and starts again, and each thread of the new
// image inherits it. A kernel that refuses leaves the process as it was.
func pin(cpus []int) error {
	if os.Getenv(pinnedVar) != "" {
		return nil
	}
	var set unix.CPUSet
	for _, c := range cpus {
		set.Set(c)
	}
	runtime.LockOSThread()
	if err := unix.SchedSetaffinity(0, &set); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(self, os.Args, append(os.Environ(), pinnedVar+"=1"))
}

func cpuList(s string) ([]int, error) {
	var cpus []int
	for _, f := range strings.Split(s, ",") {
		n, err := strconv.Atoi(f)
		if err != nil {
			return nil, err
		}
		cpus = append(cpus, n)
	}
	return cpus, nil
}

type work struct {
	runs            int
	quick           bool
	inputs, dir     string
	tmp, addr, call string
	info            map[string]string
}

// worker runs one workload in the way that started it and prints its runs.
func worker(args []string) error {
	f := flag.NewFlagSet("worker", flag.ContinueOnError)
	w := work{info: map[string]string{}}
	name := f.String("workload", "", "")
	cpus := f.String("cpus", "", "")
	f.IntVar(&w.runs, "runs", 1, "")
	f.BoolVar(&w.quick, "quick", false, "")
	f.StringVar(&w.inputs, "inputs", "", "")
	f.StringVar(&w.dir, "dir", "", "")
	f.StringVar(&w.tmp, "tmp", "", "")
	f.StringVar(&w.addr, "addr", "", "")
	f.StringVar(&w.call, "call", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	list, err := cpuList(*cpus)
	if err != nil {
		return err
	}
	if err := pin(list); err != nil {
		w.info["unpinned"] = err.Error()
	}
	// A task under sandbox sees each processor of the host, so every way
	// states the number.
	runtime.GOMAXPROCS(len(list))
	os.Setenv("GOMAXPROCS", strconv.Itoa(len(list)))
	for _, d := range []string{w.dir, w.tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	once, done, err := w.workload(*name)
	if err != nil {
		return err
	}
	defer done()
	n := w.runs
	if !w.quick {
		n++
	}
	out := output{Info: w.info}
	for range n {
		values, err := once()
		if err != nil {
			return err
		}
		out.Runs = append(out.Runs, values)
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}

// timed returns the seconds that f takes.
func timed(f func() error) (float64, error) {
	start := time.Now()
	err := f()
	return time.Since(start).Seconds(), err
}

// one is a workload that is one timed function.
func one(key string, f func() error) func() (map[string]float64, error) {
	return func() (map[string]float64, error) {
		s, err := timed(f)
		return map[string]float64{key: s}, err
	}
}

func command(env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, lastLines(out.String()))
	}
	return nil
}

func untar(file, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return command(nil, "tar", "--no-same-owner", "-xf", file, "-C", dir)
}

// workload returns one run of the workload name, and what removes its files.
func (w work) workload(name string) (func() (map[string]float64, error), func(), error) {
	none := func() {}
	switch name {
	case "compute":
		buf := make([]byte, 1<<20)
		return one(name, func() error {
			h := sha256.New()
			for range hashBytes / len(buf) {
				h.Write(buf)
			}
			h.Sum(nil)
			return nil
		}), none, nil
	case "syscalls":
		from, err := syscall.Open("/dev/zero", syscall.O_RDONLY, 0)
		if err != nil {
			return nil, nil, err
		}
		to, err := syscall.Open("/dev/null", syscall.O_WRONLY, 0)
		if err != nil {
			return nil, nil, err
		}
		return one(name, func() error {
			var b [1]byte
			for range syscallN {
				if _, err := syscall.Read(from, b[:]); err != nil {
					return err
				}
				if _, err := syscall.Write(to, b[:]); err != nil {
					return err
				}
			}
			return nil
		}), none, nil
	case "processes":
		// The program is its own "true", so that each way executes the
		// same file.
		self, err := os.Executable()
		if err != nil {
			return nil, nil, err
		}
		return one(name, func() error {
			for range processN {
				if err := exec.Command(self, "true").Run(); err != nil {
					return err
				}
			}
			return nil
		}), none, nil
	case "files-volume", "files-tmp":
		dir := filepath.Join(w.dir, "files")
		if name == "files-tmp" {
			dir = filepath.Join(w.tmp, "files")
		}
		if err := os.RemoveAll(dir); err != nil {
			return nil, nil, err
		}
		version, err := exec.Command("git", "--version").Output()
		if err != nil {
			return nil, nil, err
		}
		w.info["git"] = strings.TrimSpace(string(version))
		return one(name, func() error {
			if err := untar(filepath.Join(w.inputs, "tree.tar"), dir); err != nil {
				return err
			}
			if err := command(nil, "git", "-C", dir, "status", "--porcelain"); err != nil {
				return err
			}
			return os.RemoveAll(dir)
		}), func() { os.RemoveAll(dir) }, nil
	case "build":
		return w.build()
	case "net-stream":
		return one(name, w.stream), none, nil
	case "net-conns":
		return func() (map[string]float64, error) {
			s, err := timed(func() error {
				for range connN {
					if err := w.echo(); err != nil {
						return err
					}
				}
				return nil
			})
			return map[string]float64{name: s * 1000 / connN}, err
		}, none, nil
	case "calls":
		return w.calls, none, nil
	}
	return nil, nil, fmt.Errorf("no workload %q", name)
}

// build builds the tree with its vendored modules. Each run builds with an
// empty cache and again with the cache that the first left. With quick, one
// build that is not measured fills the cache.
func (w work) build() (func() (map[string]float64, error), func(), error) {
	src, cache := filepath.Join(w.dir, "src"), filepath.Join(w.dir, "gocache")
	done := func() {
		os.RemoveAll(src)
		os.RemoveAll(cache)
	}
	done()
	if err := untar(filepath.Join(w.inputs, "src.tar"), src); err != nil {
		return nil, nil, err
	}
	env := append(os.Environ(),
		"CGO_ENABLED=0", "GOFLAGS=-mod=vendor", "GOENV=off", "GOWORK=off", "GOPROXY=off",
		"GOTOOLCHAIN=local", "GOCACHE="+cache, "GOPATH="+filepath.Join(w.tmp, "go"), "HOME="+w.tmp,
		// The temporary files of the build are in memory, as in a task.
		"TMPDIR="+w.tmp)
	cmd := exec.Command("go", "env", "GOVERSION")
	cmd.Env = env
	version, err := cmd.Output()
	if err != nil {
		return nil, nil, fmt.Errorf("go env: %w", err)
	}
	w.info["go"] = strings.TrimSpace(string(version))
	build := func() error { return command(env, "go", "-C", src, "build", "./...") }
	if w.quick {
		if err := build(); err != nil {
			return nil, nil, err
		}
		return one("build-warm", build), done, nil
	}
	return func() (map[string]float64, error) {
		if err := os.RemoveAll(cache); err != nil {
			return nil, err
		}
		cold, err := timed(build)
		if err != nil {
			return nil, err
		}
		warm, err := timed(build)
		return map[string]float64{"build-cold": cold, "build-warm": warm}, err
	}, done, nil
}

// The server of the network rows reads one byte: 's' asks for the stream, and
// each other byte comes back.
func (w work) ask(b byte) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", w.addr, 10*time.Second)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(5 * time.Minute))
	if _, err := c.Write([]byte{b}); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (w work) stream() error {
	c, err := w.ask('s')
	if err != nil {
		return err
	}
	defer c.Close()
	n, err := io.Copy(io.Discard, c)
	if err == nil && n != streamBytes {
		err = fmt.Errorf("the stream ended after %d bytes", n)
	}
	return err
}

func (w work) echo() error {
	c, err := w.ask('e')
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = io.ReadFull(c, make([]byte, 1))
	return err
}

func serveStreams(l net.Listener) {
	buf := make([]byte, 1<<16)
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			var b [1]byte
			if _, err := io.ReadFull(c, b[:]); err != nil {
				return
			}
			if b[0] != 's' {
				c.Write(b[:])
				return
			}
			for sent := 0; sent < streamBytes; sent += len(buf) {
				if _, err := c.Write(buf); err != nil {
					return
				}
			}
		}()
	}
}

// client returns a client with no connection, and what closes it. A call that
// starts with "unix:" goes to the socket of the server, and each other one is a
// name that the Linker leads to.
func (w work) client() (*http.Client, string, func()) {
	if socket, ok := strings.CutPrefix(w.call, "unix:"); ok {
		t := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}
		return &http.Client{Transport: t, Timeout: time.Minute}, "http://sealab/bench/Echo", t.CloseIdleConnections
	}
	t := connectclient.New("/run/sealab/sealab.sock", "")
	return &http.Client{Transport: t, Timeout: time.Minute}, "http://sealab" + w.call + "/Echo", t.Close
}

func post(c *http.Client, url string) error {
	resp, err := c.Post(url, "application/json", strings.NewReader("{}"))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = errors.New(resp.Status + ": " + lastLines(string(b)))
	}
	return err
}

// calls measures the round trip and the count on one connection, and the time
// from no connection to the answer of a first call.
func (w work) calls() (map[string]float64, error) {
	c, url, end := w.client()
	defer end()
	if err := post(c, url); err != nil {
		return nil, err
	}
	rtt, err := timed(func() error {
		for range rttN {
			if err := post(c, url); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	count := 0
	for start := time.Now(); time.Since(start) < countFor; count++ {
		if err := post(c, url); err != nil {
			return nil, err
		}
	}
	var open float64
	for range openN {
		c, url, end := w.client()
		s, err := timed(func() error { return post(c, url) })
		end()
		if err != nil {
			return nil, err
		}
		open += s
	}
	return map[string]float64{"call-rtt": rtt * 1e6 / rttN, "call-count": float64(count), "call-open": open * 1e6 / openN}, nil
}

// smallAnswer is the handler of the calls rows. It is not of service.Handler,
// so its calls send no span.
var smallAnswer = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	rw.Header().Set("Content-Type", "application/json")
	io.WriteString(rw, "{}")
})

// serveCalls is the service of the calls rows. A task of another realm reaches
// the name bench through the Linker, and speaks HTTP/2 on the connection that
// the server takes as a delivery of connect/v1. A process of the host reaches
// the plain socket beside it, and speaks HTTP/1.1. So the rows compare the two
// protocols too: docs/notes/call-cost.md.
func serveCalls(cpus string) error {
	list, err := cpuList(cpus)
	if err != nil {
		return err
	}
	// A kernel that refuses leaves the server as it was, as a worker.
	if err := pin(list); err != nil {
		fmt.Fprintln(os.Stderr, "not pinned:", err)
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	l, err := service.ListenNamed(service.ServeDir, "plain")
	if err != nil {
		return err
	}
	go (&http.Server{Handler: smallAnswer, Protocols: protocols}).Serve(l)
	srv := service.NewServer(smallAnswer)
	srv.Protocols = protocols
	return service.ServeNamed(context.Background(), "bench", srv)
}
