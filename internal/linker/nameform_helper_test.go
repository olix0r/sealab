package linker

import "tangled.org/olix0r.net/sealab/internal/paths"

// asPaths returns bind with each side that is a name as the path that a client
// writes. The models of these tests hold the names that a bind leads to.
func asPaths(bind map[string]string) map[string]string {
	if bind == nil {
		return nil
	}
	out := make(map[string]string, len(bind))
	for left, right := range bind {
		// The key of a service of the system has a "/" and is a given path.
		if systemPath(left) {
			left = "/" + left
		}
		if systemPath(right) {
			right = "/" + right
		}
		if write, ok := paths.NameForm(left, false); ok {
			left = write
		}
		if write, ok := paths.NameForm(right, true); ok {
			right = write
		}
		out[left] = right
	}
	return out
}
