package top

import (
	"io"
	"net/http"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
)

// With the switch, the view lists through /sys/service and asks for the
// services of the system.
func TestWithTheSwitchTheViewAsksForEachService(t *testing.T) {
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
	ctx := connectclient.With(t.Context(), "")
	s, err := newClient(l.Socket).lists(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.realms) != 1 || len(s.tasks) != 1 || s.self != "t9" {
		t.Errorf("snapshot %+v", s)
	}
}
