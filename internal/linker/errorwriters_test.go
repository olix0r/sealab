package linker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// writeErrorBody is the answer that service.WriteError gives for code and message.
func writeErrorBody(code, message string) string {
	w := httptest.NewRecorder()
	service.WriteError(w, &service.Error{Code: code, Message: message})
	return w.Body.String()
}

// The refusal of a connection or a call above a bound is written to a raw
// connection too, and it cuts a long message as WriteError does.
func TestARefusalAboveABoundCutsItsMessageAsWriteErrorDoes(t *testing.T) {
	l := &boundListener{what: "a" + strings.Repeat("é", 3000), max: 1}
	message := l.what + " has 1 open connections, its bound; close one"
	if got, want := l.refusalBody(message), writeErrorBody(service.Unavailable, message); got != want {
		t.Errorf("the refusal is %d bytes, %.80q; want %d bytes, %.80q", len(got), got, len(want), want)
	}
}

// An error of the Linker's own cuts a long message as WriteError does. A
// realm chooses the length of a path, and the not_found of an earlier name of a
// system service quotes the path that the realm holds it at.
func TestAnErrorOfTheLinkerCutsItsMessageAsWriteErrorDoes(t *testing.T) {
	f := newServeFixture(t)
	path := "/a" + strings.Repeat("b", 6000)
	newNamed(t, rootCaller(f.l), `{"name":"long","bind":{"`+path+`":"/sys/task"}}`)
	a := mustCall(t, f.taskIn(t, "long"), "GET", "/sealab.task", "")
	want := writeErrorBody(service.NotFound, "not found: /sealab.task is read as /sys/task, which the realm does not hold; the realm holds that service at "+path)
	if a.status != http.StatusNotFound || string(a.body) != want {
		t.Errorf("GET answers %d, %d bytes, %.200q; want 404 and %d bytes", a.status, len(a.body), a.body, len(want))
	}
}
