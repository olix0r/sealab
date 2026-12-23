package cli

import (
	"io"
	"os"

	"tangled.org/olix0r.net/sealab/internal/gitservice"
)

// RemoteHelper runs git's helper for a remote sealab::NAME, as git runs the
// binary under the name git-remote-sealab: args are the remote's name and
// NAME. The helper calls the name NAME on the realm socket that the command
// line finds (see socketPath). It returns the exit status.
func RemoteHelper(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv Getenv) int {
	socket, err := socketPath(getenv)
	if err != nil {
		return report(err, false, "", stdout, stderr)
	}
	gitDir, _ := getenv("GIT_DIR")
	return gitservice.HelperMain(args, socket, gitDir, os.Environ(), stdin, stdout, stderr)
}
