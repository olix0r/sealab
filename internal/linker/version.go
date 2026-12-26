package linker

import (
	"context"
	"time"

	"tangled.org/olix0r.net/sealab/internal/version"
	"tangled.org/olix0r.net/sealab/service"
)

// versionWait bounds the call of the Runner for its build. The Runner answers
// from what it holds, so a longer wait tells nothing more.
const versionWait = 2 * time.Second

type versionOutput struct {
	version.Build
	Runner  *version.Build `json:"runner,omitempty" jsonschema:"The same six members for the Runner, which starts the tasks. Absent when the Runner does not say: it is older, is away or does not answer in 2 seconds."`
	Tethers *bool          `json:"tethers,omitempty" jsonschema:"true when the Runner has a path for sealab-tether, with which a realm's tethers work. It is the Runner's setting, and no test that a tether works. Absent when runner is."`
}

// versionService returns the service that says which build runs. It is the
// same for every realm that holds it.
func (l *Linker) versionService() service.Service {
	return service.Service{
		Name:        VersionPath,
		Protocol:    VersionProtocol,
		Description: "Says which build of sealab runs here, and changes nothing. Get gives the version of the Linker, which serves the sockets, with the commit of its build, the date of that commit and whether its tree had changes, and with its platform and what built its binary. It gives the same six of the Runner beside it, which starts the tasks, and says whether the Runner has a path for sealab-tether. It gives no id of the host or of an installation, no name of the host or of a user, no path, no address, no version of the kernel, and no list of realms or images. The build says which faults of older builds it may have, so a maker lends this service only to a caller that may know that.",
		Endpoints: []service.Endpoint{{
			Name:        "Get",
			Description: "Gives the builds. It takes no input. The version, the commit and the date are each absent when the build does not hold them. The answer has no error of the Runner: without an answer from the Runner, runner and tethers are absent. Errors: unavailable when sealab is restarting.",
			Examples: []service.Example{{
				Input:  `{}`,
				Output: `{"version":"v0.1.0","commit":"8989caff1564c6b4666563ea44671b4d95adaafe","date":"2026-12-26T19:17:46Z","modified":false,"platform":"linux/amd64","built_by":"nix","runner":{"version":"v0.1.0","commit":"8989caff1564c6b4666563ea44671b4d95adaafe","date":"2026-12-26T19:17:46Z","modified":false,"platform":"linux/amd64","built_by":"nix"},"tethers":true}`,
			}},
			Call: service.Typed(func(ctx context.Context, _ struct{}) (versionOutput, error) {
				out := versionOutput{Build: version.Current()}
				// The two restart apart, so each call asks. ctx is the
				// caller's: the request ends with the caller.
				ctx, cancel := context.WithTimeout(ctx, versionWait)
				defer cancel()
				if r, err := l.runner.Version(ctx); err == nil {
					out.Runner, out.Tethers = &r.Build, &r.Tethers
				}
				return out, nil
			}),
		}},
	}
}
