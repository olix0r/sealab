package inbox_test

import (
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// With SEALAB_CONNECT=1 the served name takes deliveries of connect/v1, and
// the local address stays a socket of HTTP.
func TestTheServedNameOfTheInboxTakesDeliveries(t *testing.T) {
	t.Setenv("SEALAB_CONNECT", "1")
	r := inboxRun(t)
	r.during(t, func() {
		h2 := servicetest.H2Client(servicetest.Delivered(t, filepath.Join(r.c.ServeDir, "inbox.sock"), servicetest.Delivery{Caller: "/a", Name: "inbox"}))
		resp, err := h2.Post("http://sealab/Send", "application/json", strings.NewReader(`{"text":"one"}`))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("Send: %d %s", resp.StatusCode, b)
		}
		if got := texts(r.take(t, "{}")); !slices.Equal(got, []string{"one"}) {
			t.Errorf("Take: %v", got)
		}
	})
}
