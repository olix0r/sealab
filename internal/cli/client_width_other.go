//go:build !linux

package cli

import "os"

// terminalColumns returns 0: only Linux reports the width here.
func terminalColumns(*os.File) int { return 0 }
