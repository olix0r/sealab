//go:build cgo

package telemetry

import (
	"context"
	"io"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// With SEALAB_CONNECT=1 both sockets take deliveries of connect/v1. The speaker
// comes from CONNECT, and the service states no span of a call that it takes,
// because the export of such a span is a call that it takes.
func TestTheCommandTakesDeliveries(t *testing.T) {
	t.Setenv("SEALAB_CONNECT", "1")
	dir := t.TempDir()
	socket, readSocket := sockets(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--name", svcName, "--socket", socket, "--read-name", readName, "--state", dir}, io.Discard, io.Discard)
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/ab/cd", Name: svcName, Speaker: true}))
	resp, err := h2.Post("http://sealab/Traces", "application/json", strings.NewReader(tracesOf(callSpan(spanID(1), call{"m", noon, 1, 2, 3, 4}))))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("Traces: %d", resp.StatusCode)
	}
	// A socket of deliveries that a program serves is not taken from it.
	err = serve(context.Background(), []string{"--name", svcName, "--socket", socket, "--state", t.TempDir()}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "served by another program") {
		t.Errorf("a second start ends with %v", err)
	}
	values, _ := attributes(t, kept(t, dir, "traces")[0], "resourceSpans", 0)
	if values["sealab.path"] != "/ab/cd" || values["sealab.speaker"] != speakerSystem {
		t.Errorf("the kept export has %v", values)
	}
	reader := servicetest.H2Client(servicetest.Delivered(t, readSocket, servicetest.Delivery{Caller: "/ab", Name: readName}))
	resp, err = reader.Post("http://sealab/Usage", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("Usage: %d %s", resp.StatusCode, b)
	}
}

// With no --read-name the one socket takes deliveries too.
func TestTheCommandWithNoReaderTakesDeliveries(t *testing.T) {
	t.Setenv("SEALAB_CONNECT", "1")
	socket, _ := sockets(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--name", svcName, "--socket", socket, "--state", t.TempDir()}, io.Discard, io.Discard)
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/ab/cd", Name: svcName, Speaker: true}))
	resp, err := h2.Post("http://sealab/Traces", "application/json", strings.NewReader(tracesOf(callSpan(spanID(1), call{"m", noon, 1, 2, 3, 4}))))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("Traces: %d", resp.StatusCode)
	}
}

func TestTheServiceThatTakesExportsIsUnrecorded(t *testing.T) {
	s, err := New(Config{Name: svcName, ReadName: readName, Dir: t.TempDir(), MaxBytes: DefaultMaxBytes, MaxRowsBytes: DefaultMaxRowsBytes})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.Services()[0].Unrecorded || s.ReadServices()[0].Unrecorded {
		t.Error("only the service that takes exports states no span")
	}
}
