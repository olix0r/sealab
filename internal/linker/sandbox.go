package linker

import (
	"context"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

// A realm or a task under sandbox runs under gVisor's runsc:
// docs/realm-contract.md, "A realm under sandbox". The Linker holds the
// member of each realm and decides which start is under it; the Runner holds
// the runtime (runner/sandbox.go).

// underSandbox reports whether c is under sandbox: c or a realm above it has
// the member. A realm below a realm under sandbox cannot leave it, as it
// cannot raise a limit. The caller holds mu.
func underSandbox(c *child) bool {
	for d := c; d != nil; d = d.parent {
		if d.rec.Sandbox {
			return true
		}
	}
	return false
}

// checkSandbox refuses sandbox unless the Runner says that it has a path of
// runsc. A Runner that does not answer, and one from before sandbox, has none
// for this call: a start never runs with less wall than it asked for. The
// caller holds no lock of the Linker.
func (l *Linker) checkSandbox(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, versionWait)
	defer cancel()
	if v, err := l.runner.Version(ctx); err != nil || !v.Sandbox {
		return runner.ErrNoRunsc
	}
	return nil
}
