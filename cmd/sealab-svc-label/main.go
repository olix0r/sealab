//go:build cgo

// Command sealab-svc-label runs the label service of a Bluesky labeler, as a
// service of the host or as a task of a daemon: it serves one service name on one unix socket, and
// serves the labels to Bluesky on a second socket below its state directory,
// where it also takes the appeal of an account with --appeals.
// docs/reference/label.md, "The label service", says what it does.
//
// It needs cgo, for SQLite, as sealab-svc-telemetry does.
package main

import (
	"os"

	"tangled.org/olix0r.net/sealab/internal/label"
)

func main() {
	os.Exit(label.Run(os.Args[1:], os.Stdout, os.Stderr))
}
