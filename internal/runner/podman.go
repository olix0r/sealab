package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The Runner's queries of podman go to podman's service, which the Runner
// starts as a unit of systemd. An answer of the service takes no unit and no
// process of podman. No query has a second way: while the service is down, a
// call that needs one gets unavailable. The commands that change what podman
// holds are units.

// podmanAPI starts the path of each query: the API of libpod, at the version
// of podman that sealab supports.
const podmanAPI = "/v5.0.0/libpod"

// maxPodmanAnswer bounds an answer of the service. An inspection of an image
// holds the image's whole history.
const maxPodmanAnswer = 16 << 20

// podmanStartBound bounds the wait for the service at the start of the Runner.
// It is below the time that systemd gives the Runner's own start.
const podmanStartBound = 30 * time.Second

// podmanServiceScript is the script of the unit of podman's service. Its
// arguments are podman's path and the path of the socket, and its standard
// input is a pipe whose other end the Runner alone holds. The kernel closes
// that end however the Runner ends, so the read ends then, and the script ends
// the service with SIGTERM, which systemd takes for a clean end: the unit does
// not start again. A service that fails ends with its own status, and systemd
// starts it again, with the same pipe.
//
// A shell that cannot exec ends at once, before the watcher of the pipe signals
// it. That is a failure, after which systemd starts the unit again with no end,
// also after the Runner's end. So the script first runs podman --version, and
// after a failure of it gives the watcher a second: the unit then ends with the
// Runner also with no podman to run.
//
// podman makes the socket with the mode that its umask leaves, so the script
// sets the mode. Do not set a umask: podman makes its own files under it.
const podmanServiceScript = `exec 3<&0 </dev/null
rm -f -- "$2"
{ cat <&3; kill $$; } >/dev/null &
"$1" --version >/dev/null 3<&- || { status=$?; sleep 1; exit "$status"; }
{ until [ -S "$2" ]; do sleep 0.05; done; chmod 600 -- "$2"; } 3<&- &
exec "$1" system service --time=0 "unix://$2" 3<&-
`

// errNotThere is the answer of the service for an image that podman does not
// hold.
var errNotThere = errors.New("podman holds no such image")

func (n names) podmanUnit() string { return n.baseName() + "-podman" + serviceSuffix }

// StartPodman starts podman's service on PodmanSocket, and waits until it
// answers, for podmanStartBound at most. A service that does not answer by then
// is no error: systemd keeps trying, and each query gets unavailable until it
// answers. FindSealabImage, which queries it next, still needs an answer.
//
// The unit has one name, so a unit of an earlier Runner ends before this one
// starts: a service that ends removes the socket at its path, which would be
// the new one's.
func (r *Runner) StartPodman(ctx context.Context) error {
	if len(r.PodmanSocket) > maxSocketPath {
		return fmt.Errorf("the path %s of the socket of podman's service is longer than %d bytes: give --output a shorter path", r.PodmanSocket, maxSocketPath)
	}
	alive, hold, err := os.Pipe()
	if err != nil {
		return err
	}
	defer alive.Close()
	wait, cancel := context.WithTimeout(ctx, cmp.Or(r.podmanWait, podmanStartBound))
	defer cancel()
	cmd := Command{Argv: []string{"/bin/sh", "-c", podmanServiceScript, "sh", r.Podman, r.PodmanSocket}, Stdin: alive, Daemon: true}
	pause := func() bool {
		select {
		case <-wait.Done():
			return false
		case <-time.After(20 * time.Millisecond):
			return true
		}
	}
	for {
		err = r.Manager.Start(wait, r.names.podmanUnit(), "app.slice", "sealab asks podman", cmd)
		if !errors.Is(err, ErrExists) || !pause() {
			break
		}
	}
	if err != nil {
		hold.Close()
		return fmt.Errorf("the unit %s of podman's service does not start: %w", r.names.podmanUnit(), err)
	}
	r.podmanHold = hold
	for {
		status, _, err := r.getPodman(wait, "/_ping", nil)
		if err == nil && status == http.StatusOK {
			return nil
		}
		if !pause() {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r.log().Warn("podman's service does not answer yet", slog.String("unit", r.names.podmanUnit()), slog.Any("error", err))
			return nil
		}
	}
}

// getPodman asks the service for path, and returns the status and the body of
// its answer.
func (r *Runner) getPodman(ctx context.Context, path string, query url.Values) (int, []byte, error) {
	r.podmanOnce.Do(func() {
		r.podmanClient = &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", r.PodmanSocket)
			},
		}}
	})
	u := url.URL{Scheme: "http", Host: "podman", Path: podmanAPI + path, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, nil, err
	}
	res, err := r.podmanClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxPodmanAnswer))
	return res.StatusCode, body, err
}

// queryPodman reads the answer of the service for path into out, within
// queryBound. It returns errNotThere for an image that podman does not hold, and
// unavailable when the service gives no answer. The log says so once for each
// time that the service is lost.
func (r *Runner) queryPodman(ctx context.Context, path string, query url.Values, out any) error {
	bounded, cancel := context.WithTimeout(ctx, cmp.Or(r.queryBound, checkBound))
	defer cancel()
	status, body, err := r.getPodman(bounded, path, query)
	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		if !r.podmanDown.Swap(true) {
			r.log().Error("podman's service does not answer", slog.String("unit", r.names.podmanUnit()), slog.Any("error", err))
		}
		return service.Errorf(service.Unavailable, "podman's service, %s, does not answer on its socket", r.names.podmanUnit())
	}
	r.podmanDown.Store(false)
	// podman answers 404 for each failure of its lookup of an image, also one
	// of its storage, and for a route that it does not have. The cause alone
	// says that the image is missing.
	var said struct{ Cause string }
	switch {
	case status == http.StatusOK:
		return json.Unmarshal(body, out)
	case status == http.StatusNotFound && json.Unmarshal(body, &said) == nil && said.Cause == "image not known":
		return errNotThere
	}
	return fmt.Errorf("podman's service answered %d: %.200q", status, body)
}

// podmanFilter is the query of a list that has the filter key=value.
func podmanFilter(key, value string) url.Values {
	filters, _ := json.Marshal(map[string][]string{key: {value}})
	return url.Values{"filters": {string(filters)}}
}

// inspect reads the image name from the service.
func (r *Runner) inspect(ctx context.Context, name string) (*taskImage, error) {
	var got struct {
		ID     string `json:"Id"`
		RootFS struct{ Layers []string }
		Config struct {
			User, WorkingDir, StopSignal string
			Env, Entrypoint, Cmd         []string
			Labels                       map[string]string
		}
	}
	if err := r.queryPodman(ctx, "/images/"+name+"/json", nil, &got); err != nil {
		return nil, err
	}
	c := got.Config
	return &taskImage{Layers: len(got.RootFS.Layers), Workdir: c.WorkingDir, ID: got.ID, User: c.User, Label: c.Labels["devcontainer.metadata"], StopSignal: c.StopSignal, Env: c.Env, Entrypoint: c.Entrypoint, Cmd: c.Cmd}, nil
}
