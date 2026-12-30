package main

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestTheGateNeedsItsFlags(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--name", "gate"}, "--name and --state"},
		{[]string{"--state", dir}, "--name and --state"},
		{[]string{"--name", "gate", "--state", dir, "more"}, "no argument"},
		{[]string{"--name", "a/b", "--state", dir}, "not a service name"},
		{[]string{"--name", "gate", "--state", "d"}, "absolute --state"},
		{[]string{"--name", "gate", "--state", dir, "--work", "w"}, "absolute --state, --work and --crates"},
		{[]string{"--name", "gate", "--state", dir, "--crates", "c"}, "--work and --crates"},
	} {
		if err := serve(t.Context(), c.args, io.Discard); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.args, err)
		}
	}
}

// A gate that cannot serve ends, and does not wait for its worker.
func TestAGateThatCannotServeEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, []string{"--name", "gate", "--state", t.TempDir()}, io.Discard) }()
	select {
	case err := <-done:
		if err == nil {
			t.Skip("this task serves: it has a directory for its sockets")
		}
	case <-time.After(10 * time.Second):
		t.Error("the gate has not ended")
	}
}
