package sealab

import _ "embed"

// The unit files of the Linker, the Runner and the telemetry service, which "sealab host install"
// fills in. A build of Nix takes its source from a set of files
// (nix/packages.nix), which lists each of these.
var (
	//go:embed units/sealab-runner.container
	RunnerUnit string
	//go:embed units/sealab-linker.container
	LinkerUnit string
	//go:embed units/sealab-telemetry.container
	TelemetryUnit string
)
