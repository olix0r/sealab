package runner

import (
	"cmp"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// socketPath returns the path of a socket in a new directory with a short
// name: the directory of a test of a long name is longer than a socket binds.
func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "podman.sock")
}

// serveAt serves h on the unix socket at path until the end of the test, or
// until the function that it returns is called.
func serveAt(t *testing.T, path string, h http.Handler) (stop func()) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Error(err)
		return func() {}
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	stop = func() { srv.Close() }
	t.Cleanup(stop)
	return stop
}

// service serves a stand-in of podman's service for f on a new socket, and
// returns its path.
func (f *fakeManager) service(t *testing.T) string {
	t.Helper()
	path := socketPath(t)
	serveAt(t, path, f.podmanAPI())
	return path
}

// podmanAPI answers as podman's service, from what f holds of volumes,
// containers and images, and keeps each query in f.queries. An image is, with
// no f.inspect, one of one layer with no WORKDIR.
func (f *fakeManager) podmanAPI() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path, ok := strings.CutPrefix(req.URL.Path, "/v5.0.0/libpod")
		if !ok {
			http.NotFound(w, req)
			return
		}
		if path == "/_ping" {
			io.WriteString(w, "OK")
			return
		}
		var filters map[string][]string
		if q := req.URL.Query().Get("filters"); q != "" {
			json.Unmarshal([]byte(q), &filters)
		}
		query := path
		for _, k := range []string{"label", "volume"} {
			for _, v := range filters[k] {
				query += " " + k + "=" + v
			}
		}
		f.mu.Lock()
		f.queries = append(f.queries, query)
		arrived := f.arrived
		f.mu.Unlock()
		name, isImage := strings.CutPrefix(strings.TrimSuffix(path, "/json"), "/images/")
		isImage = isImage && path != "/images/json"
		if arrived != nil {
			kind := ""
			switch {
			case isImage:
				kind = "image"
			case path == "/volumes/json":
				kind = "--filter=label=" + filters["label"][0]
			}
			if status, body, ok := arrived(kind); ok {
				w.WriteHeader(status)
				io.WriteString(w, body)
				return
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case path == "/volumes/json":
			var all []podmanVolume
			if f.asked != "" {
				if err := json.Unmarshal([]byte(f.asked), &all); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			all = slices.DeleteFunc(all, func(v podmanVolume) bool {
				_, has := v.Labels[filters["label"][0]]
				return !has
			})
			json.NewEncoder(w).Encode(slices.Concat([]podmanVolume{}, all))
		case path == "/images/json":
			io.WriteString(w, cmp.Or(f.imageList, "[]"))
		case path == "/containers/json" && req.URL.Query().Get("all") == "true":
			if f.containers == "" {
				io.WriteString(w, "[]")
				return
			}
			io.WriteString(w, f.containers)
		case isImage:
			status, body := http.StatusOK, inspected("")
			if f.inspect != nil {
				status, body = f.inspect(name)
			}
			w.WriteHeader(status)
			io.WriteString(w, body)
		default:
			http.NotFound(w, req)
		}
	})
}

// lists are the queries of the two lists of volumes, sorted.
var lists = []string{"/volumes/json label=sealab.realm", "/volumes/json label=sealab.volume"}

// listed returns the queries of the lists of volumes that f's service got,
// sorted: the Runner asks them at the same time.
func listsOf(f *fakeManager) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var got []string
	for _, q := range f.queries {
		if strings.HasPrefix(q, "/volumes/") {
			got = append(got, q)
		}
	}
	slices.Sort(got)
	return got
}

// hostPodman returns the socket of a stand-in of podman's service that lists
// the volumes of volumes, and has no image.
func hostPodman(t *testing.T, volumes string) string {
	t.Helper()
	f := newFake()
	f.asked = volumes
	f.inspect = func(string) (int, string) { return http.StatusNotFound, noImage }
	return f.service(t)
}

// noImage is what podman's service answers for an image that the host does not
// have.
const noImage = `{"cause":"image not known","message":"failed to find image","response":404}`
