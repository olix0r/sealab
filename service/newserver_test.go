package service_test

import (
	"net/http"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

func TestNewServerHasTheDefaultsOfAServer(t *testing.T) {
	h := http.NotFoundHandler()
	s := service.NewServer(h)
	if s.Handler == nil || s.ReadHeaderTimeout != 10*time.Second || !s.DisableGeneralOptionsHandler {
		t.Errorf("the server is %v %v %v", s.Handler, s.ReadHeaderTimeout, s.DisableGeneralOptionsHandler)
	}
	if s.HTTP2 == nil || s.HTTP2.WriteByteTimeout != 30*time.Second {
		t.Errorf("a client that takes no byte keeps its connection: %+v", s.HTTP2)
	}
	if s.ReadTimeout != 0 || s.WriteTimeout != 0 {
		t.Errorf("a stream has no bound of time here: %v %v", s.ReadTimeout, s.WriteTimeout)
	}
}
