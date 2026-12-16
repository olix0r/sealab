//go:build !race

package linker

// raceDetector reports whether the test binary runs with the race detector.
// Go has no public way to ask at run time.
const raceDetector = false
