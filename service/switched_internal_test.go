package service

import (
	"io"
	"testing"
)

// packets gives one result of a read at each call: no bytes and the end for an
// empty string, and else the string.
type packets []string

func (p *packets) Read(b []byte) (int, error) {
	if len(*p) == 0 {
		return 0, io.EOF
	}
	s := (*p)[0]
	*p = (*p)[1:]
	if s == "" {
		return 0, io.EOF
	}
	return copy(b, s), nil
}

// Linux can give the end once of a delivery whose SWITCHED is queued, when the
// Linker sends it and closes while the server reads.
func TestASwitchedThatFollowsAnEndOfTheDeliveryIsRead(t *testing.T) {
	var b [2]byte
	n, err := readSwitched(&packets{"", string([]byte{msgSwitched})}, b[:])
	if err != nil || n != 1 || b[0] != msgSwitched {
		t.Errorf("the read gives %d bytes %v and %v, want SWITCHED", n, b[:n], err)
	}
	if n, err := readSwitched(&packets{}, b[:]); err != io.EOF || n != 0 {
		t.Errorf("a delivery that ended gives %d and %v, want the end", n, err)
	}
}
