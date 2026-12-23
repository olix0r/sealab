package service_test

import (
	"testing"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// The example of the package compiles and does not run, so this test reads the
// description of its service and calls it.
func TestTheServiceOfTheExampleIsCompleteAndAnswers(t *testing.T) {
	h := service.Handler(greeter("greet"))
	servicetest.Check(t, h, "greet")
	for body, want := range map[string]string{
		`{"name":"world"}`: `{"greeting":"hello, world"}`,
		`{"name":""}`:      `{"code":"invalid_argument","message":"name is empty"}`,
	} {
		if got := servicetest.Serve(h, "/", "POST", "/greet/Greet", body).Body.String(); got != want+"\n" {
			t.Errorf("%s: the answer is %s, want %s", body, got, want)
		}
	}
}
