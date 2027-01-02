package runner

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

// A task with a network or with tethers has the host's bundle of certificate
// authorities at CAPath, read-only. The path is sealab's own: the paths of
// distributions differ, and some pass a link, which checkImage refuses.
const (
	certsDir = "/run/sealab-certs"
	// CAPath is where a task has the bundle.
	CAPath = certsDir + "/ca-certificates.crt"
)

// CertVariables name a file of certificate authorities to the programs that
// read them: SSL_CERT_FILE to Go and to OpenSSL, and GIT_SSL_CAINFO to git,
// which in Debian uses GnuTLS and reads no SSL_CERT_FILE.
var CertVariables = []string{"SSL_CERT_FILE", "GIT_SSL_CAINFO"}

// certOptions returns the options of podman that point a task with the bundle
// at it: each of CertVariables that neither env, the task's own with its
// realm's, nor image sets. A variable that is set and empty stays. image is nil
// for a start whose image podman does not hold.
func certOptions(env map[string]string, image *taskImage) []string {
	var options []string
	for _, name := range CertVariables {
		_, set := env[name]
		if !set && image != nil {
			_, set = imageEnv(image.Env, name)
		}
		if !set {
			options = append(options, "--env="+name+"="+CAPath)
		}
	}
	return options
}

// caScript says "yes" for a file that the user of the Runner can read, at the
// path of its argument, and "no" for anything else. It runs on the host: the
// Runner runs in a container and does not see the host's files. It ends with
// status 0, so that a failed ask is not a missing file.
const caScript = `if [ -f "$1" ] && [ -r "$1" ]; then echo yes; else echo no; fi`

// hasCAFile reports whether the host has the file CAFile now.
func (r *Runner) hasCAFile(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, checkBound)
	defer cancel()
	out, err := r.Manager.Ask(ctx, r.names.once("certificates"), []string{"/bin/sh", "-c", caScript, "sh", r.CAFile})
	answer := strings.TrimSpace(string(out))
	if err == nil && answer != "yes" && answer != "no" {
		err = fmt.Errorf("the host answered %.40q", answer)
	}
	return answer == "yes", err
}

// FindCAFile looks for the file CAFile at the start of the Runner, and logs
// when the host does not show it. It stops no start of the Runner: each start
// of a task looks again.
func (r *Runner) FindCAFile(ctx context.Context) {
	if r.CAFile == "" {
		return
	}
	switch there, err := r.hasCAFile(ctx); {
	case err != nil:
		r.log().Warn("the host did not say whether it has the bundle of certificate authorities", slog.String("path", r.CAFile), slog.Any("error", err))
	case !there:
		r.log().Warn("the host has no bundle of certificate authorities, so a task starts without one", slog.String("path", r.CAFile))
	}
}
