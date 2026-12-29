package top

import (
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
)

// The view lists through /sys/service and asks for the services of the system.
func TestTheViewAsksForEachService(t *testing.T) {
	l := connecttest.New(t)
	l.Discovery(`{"realm":{"task":"t9"},"services":[]}`, map[string]string{
		"/sys/realm": `{"protocol":"sealab.olix0r.net/realm/v1"}`,
		"/sys/task":  `{"protocol":"sealab.olix0r.net/task/v1"}`,
	})
	answer := func(s string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, s) })
	}
	l.Serve("/sys/realm", "h2c", answer(`{"realms":[{"id":"r1","name":"reef"}]}`))
	l.Serve("/sys/task", "h2c", answer(`{"tasks":[{"id":"t9","state":"running"}]}`))
	s, err := newClient(l.Socket).lists(t.Context(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.realms) != 1 || len(s.tasks) != 1 || s.self != "t9" {
		t.Errorf("snapshot %+v", s)
	}
}

// A redirect of a service is no address: the view follows none, and so sends
// no call to a service that a server names.
func TestTheViewFollowsNoRedirect(t *testing.T) {
	l := connecttest.New(t)
	l.Discovery(`{"services":[]}`, map[string]string{"/sys/task": `{"protocol":"sealab.olix0r.net/task/v1"}`})
	l.Serve("/sys/task", "h2c", http.RedirectHandler("/other/List", http.StatusTemporaryRedirect))
	l.Serve("/other", "h2c", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"tasks":[]}`)
	}))
	var out struct{}
	err := newClient(l.Socket).call(t.Context(), "POST", "/sys/task/List", struct{}{}, &out)
	if !isCode(err, "unavailable") {
		t.Errorf("call: %v", err)
	}
	if slices.Contains(l.Paths(), "/other") {
		t.Errorf("asks %v", l.Paths())
	}
}
