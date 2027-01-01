package cli

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// discoveryAsks counts the asks for /sys/service that l got.
func discoveryAsks(l *connecttest.Linker) int {
	n := 0
	for _, p := range l.Paths() {
		if p == "/sys/service" {
			n++
		}
	}
	return n
}

// In a realm that does not hold /sys/service, one command asks for it once,
// also when it reads several descriptions and then says why it failed. The
// answer is the command's own: the next command asks again.
func TestOneCommandAsksForDiscoveryOnceInARealmWithoutIt(t *testing.T) {
	answers := func(body string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) })
	}
	for _, c := range []struct {
		args []string
		says string
	}{
		// A call reads the description of the name, and after its failure
		// what the realm holds.
		{[]string{"service", "call", "/nosuch/Get"}, "the realm holds no name /nosuch"},
		// A refused call of the system's reads what the realm holds, and
		// then the service.
		{[]string{"volume", "list"}, "the caller's realm does not hold /sys/volume"},
		// A view that prints its rows reads the read service and then the
		// list of the realm.
		{[]string{"view", "realm", "work", "--json"}, "the realm holds no name /sys/service"},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			l := connecttest.New(t)
			l.Serve("/sys/realm", "h2c", answers(`{"id":"abcdefgh","realms":[]}`))
			l.Serve("/sys/task", "h2c", answers(`{"tasks":[]}`))
			l.Serve("/sys/telemetry/read", "h2c", answers(`{"protocol":"`+readapi.Protocol+`"}`))
			for command := 1; command <= 2; command++ {
				code, out, errb := runConnect(l, "", c.args...)
				if code != 1 || !strings.Contains(out+errb, c.says) {
					t.Fatalf("exit %d, %q %q, want %q", code, out, errb, c.says)
				}
				if got := discoveryAsks(l); got != command {
					t.Errorf("after %d commands, %d asks for /sys/service: %q", command, got, l.Paths())
				}
			}
		})
	}
}
