package find

import (
	"errors"
	"testing"
	"time"
)

// An answer to GET of the path that is an error other than not_found is the
// error of Serves, and no decision: the next call asks again.
func TestAnErrorOtherThanNotFoundIsNoDecision(t *testing.T) {
	broken := errors.New("unavailable")
	asked := 0
	var c Cache
	for range 2 {
		serves, err := c.Serves(Task, func(string) ([]byte, error) {
			asked++
			return nil, broken
		}, func(error) bool { return false })
		if serves || !errors.Is(err, broken) {
			t.Errorf("Serves = %t, %v, want the error of get", serves, err)
		}
	}
	if asked != 2 {
		t.Errorf("get ran %d times, want 2", asked)
	}
}

// The question of one service does not wait for that of another that hangs.
func TestALookupDoesNotWaitForTheLookupOfAnotherService(t *testing.T) {
	asked, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	none := errors.New("not_found")
	notFound := func(error) bool { return true }
	var c Cache
	go c.Serves(Task, func(string) ([]byte, error) {
		close(asked)
		<-release
		return nil, none
	}, notFound)
	<-asked
	done := make(chan struct{})
	go func() {
		c.Serves(Realm, func(string) ([]byte, error) { return nil, none }, notFound)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("Serves of the realm service waits for that of the task service")
	}
}
