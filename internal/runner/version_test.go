package runner

import (
	"runtime"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/version"
	"tangled.org/olix0r.net/sealab/service"
)

// Read/Version gives the build of the Runner, and tethers says whether it has
// a path for sealab-tether.
func TestVersionGivesTheBuildAndWhetherThereIsSealabTether(t *testing.T) {
	v, c, d := version.BuildVersion, version.BuildCommit, version.BuildDate
	t.Cleanup(func() { version.BuildVersion, version.BuildCommit, version.BuildDate = v, c, d })
	version.BuildVersion, version.BuildCommit, version.BuildDate = "v1", "runnerc", "2026-12-26T00:00:00Z"
	for tether, want := range map[string]bool{"": false, "/usr/bin/sealab-tether": true} {
		r := &Runner{Manager: newFake(), SealabTether: tether}
		var out map[string]any
		callAs(t, service.Handler(r.Services()...), "/", "/"+ReadService+"/Version", `{}`, &out)
		if len(out) != 8 || out["platform"] != runtime.GOOS+"/"+runtime.GOARCH || out["built_by"] != "go" || out["version"] != "v1" || out["commit"] != "runnerc" || out["modified"] != false || out["tethers"] != want {
			t.Errorf("Version with sealab-tether %q gives %v, want tethers %v", tether, out, want)
		}
	}
}
