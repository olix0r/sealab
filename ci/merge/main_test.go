package main

import (
	"io"
	"strings"
	"testing"
)

func TestTheQueueNeedsItsFlags(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--name", "merge"}, "--name and --state"},
		{[]string{"--state", dir}, "--name and --state"},
		{[]string{"--name", "a/b", "--state", dir}, "not a service name"},
		{[]string{"--name", "merge", "--state", "d"}, "absolute --state"},
		{[]string{"--name", "merge", "--state", dir, "--gate", "gate"}, "path of a name"},
		// The queue rewinds the working branch, so it is not main.
		{[]string{"--name", "merge", "--state", dir, "--try", "main"}, "two different branches"},
		{[]string{"--name", "merge", "--state", dir, "--main", "queue/try"}, "two different branches"},
	} {
		if err := serve(t.Context(), c.args, io.Discard); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.args, err)
		}
	}
	var help strings.Builder
	serve(t.Context(), []string{"-h"}, &help)
	for _, want := range []string{`(default "sealab::s/git")`, `(default "/ci/gate")`, `(default "main")`, `(default "queue/try")`} {
		if !strings.Contains(help.String(), want) {
			t.Errorf("no %s in:\n%s", want, help.String())
		}
	}
}

// With no --remote, the queue works on the remote of its job.
func TestTheQueuesRemoteIsThatOfTheJob(t *testing.T) {
	var help strings.Builder
	serve(t.Context(), []string{"-h"}, &help)
	if !strings.Contains(help.String(), `(default "sealab::s/git")`) {
		t.Errorf("the help: %s", help.String())
	}
}
