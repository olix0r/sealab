package linker

import (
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
