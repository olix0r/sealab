package linker

import (
	"errors"
	"io"
	"net"
	"testing"
)

// endThenReply is a delivery whose first read gives the end although the reply
// is queued, as Linux can when a server sends it and closes while the Linker
// reads. With no reply, each read gives the end. The end is io.EOF, as a
// *net.UnixConn gives it.
type endThenReply struct {
	reply []byte
	reads int
}

func (d *endThenReply) WriteMsgUnix(b, oob []byte, _ *net.UnixAddr) (int, int, error) {
	return len(b), len(oob), nil
}

func (d *endThenReply) ReadMsgUnix(b, _ []byte) (int, int, int, *net.UnixAddr, error) {
	if d.reads++; d.reads == 1 {
		return 0, 0, 0, nil, io.EOF
	}
	n := copy(b, d.reply)
	if n == 0 {
		return 0, 0, 0, nil, io.EOF
	}
	return n, 0, 0, nil, nil
}

// A server closes the delivery after its REFUSE, and the refusal still reaches
// the Linker.
func TestARefusalThatFollowsAnEndOfTheDeliveryIsRead(t *testing.T) {
	client, other, err := connPair()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	defer other.Close()
	// REFUSE with the code not_found and the message gone.
	reply := []byte("\x03\x00\x09not_found\x00\x04gone")
	var refused refusal
	if _, err := deliver(&endThenReply{reply: reply}, newConnect(), client); !errors.As(err, &refused) || refused.e.Message != "gone" {
		t.Errorf("the delivery fails with %v, want the refusal of the server", err)
	}
	if _, err := deliver(&endThenReply{}, newConnect(), client); err != errNoReply {
		t.Errorf("a delivery that ended fails with %v, want no reply", err)
	}
}
