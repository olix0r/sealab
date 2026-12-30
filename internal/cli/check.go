package cli

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/printable"
)

// runCheck runs "sealab linker --check". With no --state, the records are
// those of units/sealab-linker.container: %S/sealab/state.
//
// A switch of Nix stops at an error of this command, so a check that cannot
// run returns none.
func runCheck(f linkerFlags, stdout, stderr io.Writer, getenv Getenv) error {
	env := func(name string) string {
		v, _ := getenv(name)
		return v
	}
	state := f.state
	if state == "" {
		base := env("XDG_STATE_HOME")
		if base == "" && env("HOME") != "" {
			base = filepath.Join(env("HOME"), ".local", "state")
		}
		if base != "" {
			state = filepath.Join(base, "sealab", "state")
		}
	}
	err := fmt.Errorf("%w: HOME is not set: set it, or give --state", linker.ErrNoCheck)
	if state != "" {
		err = linker.Check(linker.CheckConfig{StateDir: state})
	}
	switch {
	case errors.Is(err, linker.ErrNoCheck):
		fmt.Fprintf(stderr, "sealab: linker --check says nothing of this host: %s\n", printable.Line(oneLine(err.Error())))
		return nil
	case err != nil:
		// A refusal is no internal fault, so the line has no code.
		fmt.Fprintf(stderr, "sealab: %s\n", printable.Line(oneLine(err.Error())))
		return &exitError{code: 1}
	}
	fmt.Fprintf(stdout, "the Linker can start with the records in %s\n", state)
	return nil
}
