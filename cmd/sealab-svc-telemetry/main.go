//go:build cgo

// Command sealab-svc-telemetry runs the telemetry service, as a service of
// the host. It serves one service name on one unix socket, which takes each
// export of OTLP as JSON or as protobuf, states on it the realm path of
// the caller, keeps it, and passes it on to a next receiver when it has
// one. It can serve a second name on a second socket, which answers a
// reader from what the first kept. docs/reference/telemetry.md, "The telemetry service",
// says what it does.
//
// It is the one binary of sealab that needs cgo, for SQLite.
package main

import (
	"os"

	"tangled.org/olix0r.net/sealab/internal/telemetry"
)

func main() {
	os.Exit(telemetry.Run(os.Args[1:], os.Stdout, os.Stderr))
}
