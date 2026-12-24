package find

import (
	"errors"
	"testing"
)

// An answer to GET of the path that is an error other than not_found is the
// error of Find, and no decision: the next call asks again.
func TestAnErrorOtherThanNotFoundIsNoDecision(t *testing.T) {
	broken := errors.New("unavailable")
	asked := 0
	var c Cache
	for range 2 {
		name, err := c.Find(Task, func(string) ([]byte, error) {
			asked++
			return nil, broken
		}, func(error) bool { return false })
		if name != "" || !errors.Is(err, broken) {
			t.Errorf("Find = %q, %v, want the error of get", name, err)
		}
	}
	if asked != 2 {
		t.Errorf("get ran %d times, want 2", asked)
	}
}
