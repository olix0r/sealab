package host

import "os"

// UsrBin is the directory of the programs of a host as the files of units/ and
// the defaults of "sealab runner" name it.
const UsrBin = "/usr/bin"

// ProgramDir is the directory that holds the programs of the host, such as
// podman, systemd-cat and mkdir: UsrBin, or that of NixOS when it holds podman and
// UsrBin does not. root stands before each path that it reads, and is empty but
// in a test.
func ProgramDir(root string) string {
	for _, dir := range []string{UsrBin, "/run/current-system/sw/bin"} {
		if Executable(root + dir + "/podman") {
			return dir
		}
	}
	return UsrBin
}

// Executable reports whether path is a regular file that some user may run.
func Executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}
