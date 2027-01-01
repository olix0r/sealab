package servicetest

// A stand-in for the side of the Linker in the protocol
// sealab.olix0r.net/connect/v1, "The server's side".

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Delivery is what a stand-in of the Linker states in a CONNECT.
type Delivery struct {
	// Trace is the traceparent of the connection. Empty gives a fixed one.
	Trace   string
	Speaker bool
	// Caller is the realm path of the caller, and Name the name as the server
	// serves it.
	Caller, Name, Rest, Label string
	// Early is what the Linker read after the head of the ask.
	Early string
}

// DeliveryTrace is the Trace of a Delivery that states none.
const DeliveryTrace = "00-4bf92f3577b34da6a3ce929d0e0e4736-b7ad6b7169203331-01"

// Message is the CONNECT of d.
func (d Delivery) Message() []byte {
	trace := d.Trace
	if trace == "" {
		trace = DeliveryTrace
	}
	b := []byte{1}
	b = append(b, "0123456789abcdef"...)
	b = append(b, trace...)
	speaker := byte(0)
	if d.Speaker {
		speaker = 1
	}
	b = append(b, speaker)
	for _, s := range []string{d.Caller, d.Name, d.Rest, d.Label, d.Early} {
		b = binary.BigEndian.AppendUint16(b, uint16(len(s)))
		b = append(b, s...)
	}
	return b
}

// Send connects to the server on socket, sends message with the descriptors
// fds, and returns the delivery, which closes at the end of the test. It closes
// fds after the send, as the Linker keeps no copy of a client's connection that
// it gave away, so the client sees the end when the server closes it. Send
// waits for a server that does not listen yet.
func Send(t testing.TB, socket string, message []byte, fds ...int) *net.UnixConn {
	t.Helper()
	d, err := send(t, socket, message, fds...)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// send is Send with its error, for a goroutine that is not the test's.
func send(t testing.TB, socket string, message []byte, fds ...int) (*net.UnixConn, error) {
	var c net.Conn
	var err error
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		c, err = net.Dial("unixpacket", socket)
		if err == nil {
			break
		}
		if time.Now().After(end) || !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("no delivery to %s: %w", socket, err)
		}
	}
	d := c.(*net.UnixConn)
	t.Cleanup(func() { d.Close() })
	d.SetDeadline(time.Now().Add(5 * time.Second))
	var rights []byte
	if len(fds) > 0 {
		rights = syscall.UnixRights(fds...)
	}
	if _, _, err := d.WriteMsgUnix(message, rights, nil); err != nil {
		return nil, err
	}
	for _, fd := range fds {
		syscall.Close(fd)
	}
	return d, nil
}

// Pair returns the two ends of a client's connection: the client's, and the
// descriptor that goes with a CONNECT, which Send closes. The end of the test
// closes the client's end.
func Pair(t testing.TB) (client net.Conn, server int) {
	t.Helper()
	client, server, err := pair(t)
	if err != nil {
		t.Fatal(err)
	}
	return client, server
}

// pair is Pair with its error.
func pair(t testing.TB) (client net.Conn, server int, err error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, 0, err
	}
	f := os.NewFile(uintptr(fds[0]), "client")
	defer f.Close()
	client, err = net.FileConn(f)
	if err != nil {
		syscall.Close(fds[1])
		return nil, 0, err
	}
	t.Cleanup(func() { client.Close() })
	return client, fds[1], nil
}

// Reply reads the next message of the delivery d.
func Reply(t testing.TB, d *net.UnixConn) []byte {
	t.Helper()
	b := make([]byte, 8192)
	n, err := d.Read(b)
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("no answer to a delivery: %v", err)
	}
	return b[:n]
}

// Switched is the message SWITCHED.
var Switched = []byte{4}

// Delivered makes one delivery to the server on socket, takes its ACCEPT for
// h2c, sends SWITCHED, and returns the client's end of the connection.
func Delivered(t testing.TB, socket string, d Delivery) net.Conn {
	t.Helper()
	client, err := delivered(t, socket, d)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func delivered(t testing.TB, socket string, d Delivery) (net.Conn, error) {
	client, server, err := pair(t)
	if err != nil {
		return nil, err
	}
	delivery, err := send(t, socket, d.Message(), server)
	if err != nil {
		return nil, err
	}
	defer delivery.Close()
	reply := make([]byte, 8192)
	n, err := delivery.Read(reply)
	if string(reply[:n]) != "\x02\x01\x00\x00" {
		return nil, fmt.Errorf("the server answers CONNECT with %q and %v, want ACCEPT for h2c", reply[:n], err)
	}
	if _, err := delivery.Write(Switched); err != nil {
		return nil, err
	}
	return client, nil
}

// Client returns a client of the server on socket. Each connection that it
// makes is a delivery as d states it, so d.Caller is the caller of each call
// and d.Name the name that the server serves. It speaks HTTP/1.1, and a
// request names the endpoint alone, such as POST http://sealab/File. It follows
// no redirect, because a service sends none. A test can change its
// http.Transport before the first request.
func Client(t testing.TB, socket string, d Delivery) *http.Client {
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return delivered(t, socket, d)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{
		Timeout: 10 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// H2Client returns a client that speaks HTTP/2 by prior knowledge on conn, the
// one connection that it has.
//
// MaxConnsPerHost makes a request wait for that connection. With no such bound,
// a request dials again when the connection is not yet among the idle ones of
// the Transport, and fails. It can be so also after the first answer, because
// the Transport gives a new connection to its first request before it keeps it.
func H2Client(conn net.Conn) *http.Client {
	var used atomic.Bool
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		Protocols:       protocols,
		MaxConnsPerHost: 1,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			if used.Swap(true) {
				return nil, errors.New("the stand-in has one connection")
			}
			return conn, nil
		},
	}}
}
