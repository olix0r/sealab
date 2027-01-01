//go:build !linux

package cli

import (
	"context"

	"golang.org/x/term"
)

// readHidden reads one line from the terminal fd with its echo off. Only Linux
// ends the read with ctx.
func readHidden(_ context.Context, fd int) ([]byte, error) { return term.ReadPassword(fd) }
