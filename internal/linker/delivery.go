package linker

// The server's side of sealab.olix0r.net/connect/v1, as the Linker speaks it:
// docs/reference/connect.md, "The server's side". A delivery is one
// SOCK_SEQPACKET connection to a server's socket, and each packet of it is one
// message.

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"time"

	"golang.org/x/sys/unix"

	"tangled.org/olix0r.net/sealab/service"
)

// The types of the messages of a delivery.
const (
	msgConnect  = 1
	msgAccept   = 2
	msgRefuse   = 3
	msgSwitched = 4
)

// The values of Sealab-Wire.
const (
	wireH2C    = "h2c"
	wireHTTP1  = "http/1.1"
	wireFrames = "frames"
)

// wireOf holds the value of Sealab-Wire of each byte of an ACCEPT.
var wireOf = map[byte]string{1: wireH2C, 2: wireHTTP1, 3: wireFrames}

const (
	// deliverTimeout bounds the connect to a server and the wait for its
	// answer.
	deliverTimeout = 30 * time.Second
	// maxRefusalCode and maxRefusalMessage bound the strings of a REFUSE.
	maxRefusalCode    = 32
	maxRefusalMessage = 4096
	// maxReply is the longest answer of a server: a REFUSE.
	maxReply = 1 + 2 + maxRefusalCode + 2 + maxRefusalMessage
	// maxTaskID is the longest task id of an ACCEPT.
	maxTaskID = 32
	// handWait bounds one write of the Linker on a connection that it gives
	// away.
	handWait = time.Second
)

// destination is where a name that is a service leads now: the Linker, for a
// name that it serves itself, or a server, which takes a delivery.
type destination struct {
	system bool
	// name is the name as the server serves it, and realm the path of the
	// server's realm. For a server of sys, the Linker too, name is the path
	// below sys: one socket serves each name of a unit.
	name  string
	realm service.RealmPath
	// host is, for a server of sys, the key of its path at the root, which is how
	// the server names itself in its description and how the log names it. It is
	// empty for any other server.
	host string
	// key and task are those of a server that is a daemon or a task: task is the
	// task whose socket a delivery dials, or "" when a daemon has no live task.
	key  serveKey
	task string
	// path is the path of that task, from which the server's own exports come,
	// and for any other server the path of its realm.
	path service.RealmPath
	// dial opens a delivery. It is nil for the Linker itself, and for a daemon
	// with no live task.
	dial func(context.Context) (net.Conn, error)
}

// inSystem reports whether the server is in the realm sys.
func (d *destination) inSystem() bool { return d.host != "" }

// connectMsg is a CONNECT.
type connectMsg struct {
	id    [16]byte
	trace string
	// speaker says that the Linker sends its own export, and that caller is
	// the path that the export is about.
	speaker      bool
	caller, name string
	rest, label  string
	early        []byte
}

// newConnect returns a CONNECT with a new id.
func newConnect() (m connectMsg) {
	rand.Read(m.id[:])
	return m
}

// encode returns the message: the type, the id, the trace, the byte speaker,
// and each string with its length.
func (m connectMsg) encode() []byte {
	b := append([]byte{msgConnect}, m.id[:]...)
	b = append(b, m.trace...)
	speaker := byte(0)
	if m.speaker {
		speaker = 1
	}
	b = append(b, speaker)
	for _, s := range []string{m.caller, m.name, m.rest, m.label, string(m.early)} {
		b = binary.BigEndian.AppendUint16(b, uint16(len(s)))
		b = append(b, s...)
	}
	return b
}

// accepted is an ACCEPT.
type accepted struct{ wire, task string }

var (
	errNoReply     = service.Errorf(service.Unavailable, "the server does not answer")
	errBrokenReply = service.Errorf(service.Internal, "the server answered with a message that breaks the protocol")
)

// refusal is the error of a server's REFUSE, which is apart from a delivery
// that failed.
type refusal struct{ e *service.Error }

func (r refusal) Error() string { return r.e.Error() }

func (r refusal) Unwrap() error { return r.e }

// packetConn is what deliver needs of a delivery, a *net.UnixConn.
type packetConn interface {
	WriteMsgUnix(b, oob []byte, addr *net.UnixAddr) (n, oobn int, err error)
	ReadMsgUnix(b, oob []byte) (n, oobn, flags int, addr *net.UnixAddr, err error)
}

// deliver sends m on the delivery conn, with the descriptor of client, and
// returns the server's ACCEPT. A REFUSE is the error with the server's code and
// message. The caller bounds the time by the deadline of conn.
func deliver(conn packetConn, m connectMsg, client net.Conn) (accepted, error) {
	var sendErr error
	err := withFD(client, func(fd int) {
		_, _, sendErr = conn.WriteMsgUnix(m.encode(), unix.UnixRights(fd), nil)
	})
	if cmp.Or(err, sendErr) != nil {
		return accepted{}, errNoReply
	}
	// The server's answer carries no descriptor: with no room for one, the
	// kernel closes what a server sends.
	b := make([]byte, maxReply+1)
	n, _, flags, _, err := conn.ReadMsgUnix(b, nil)
	// A server closes the delivery as soon as it has sent REFUSE. Linux can
	// then give a read that does not block the end of the delivery before it
	// gives that message, and a second read finds it.
	if err == io.EOF {
		n, _, flags, _, err = conn.ReadMsgUnix(b, nil)
	}
	if err != nil || n == 0 {
		return accepted{}, errNoReply
	}
	if flags&unix.MSG_TRUNC != 0 {
		return accepted{}, errBrokenReply
	}
	return parseReply(b[:n])
}

// switched tells the server that the 101 is on the wire.
func switched(conn *net.UnixConn) error {
	conn.SetWriteDeadline(time.Now().Add(handWait))
	_, err := conn.Write([]byte{msgSwitched})
	return err
}

// parseReply reads an ACCEPT or a REFUSE.
func parseReply(b []byte) (accepted, error) {
	str := func(max int) (string, bool) {
		if len(b) < 2 {
			return "", false
		}
		n := int(binary.BigEndian.Uint16(b))
		if n > max || len(b) < 2+n {
			return "", false
		}
		s := string(b[2 : 2+n])
		b = b[2+n:]
		return s, true
	}
	switch kind := b[0]; {
	case kind == msgAccept && len(b) >= 2 && wireOf[b[1]] != "":
		wire := wireOf[b[1]]
		b = b[2:]
		task, ok := str(maxTaskID)
		if ok && len(b) == 0 && (task == "" || service.ValidID(task)) {
			return accepted{wire, task}, nil
		}
	case kind == msgRefuse:
		b = b[1:]
		code, ok := str(maxRefusalCode)
		message, ok2 := str(maxRefusalMessage)
		codes := []string{service.InvalidArgument, service.NotFound, service.AlreadyExists, service.Internal, service.Unavailable}
		if ok && ok2 && len(b) == 0 && slices.Contains(codes, code) {
			return accepted{}, refusal{&service.Error{Code: code, Message: message}}
		}
	}
	return accepted{}, errBrokenReply
}

// dialDelivery connects to a server by dial, and bounds the connect and each
// message of the delivery by wait, when it is above 0, and by the life of ctx.
// The caller closes the connection, which the function that it returns does.
func dialDelivery(ctx context.Context, wait time.Duration, dial func(context.Context) (net.Conn, error)) (*net.UnixConn, func(), error) {
	cancel := context.CancelFunc(func() {})
	if wait > 0 {
		ctx, cancel = context.WithTimeout(ctx, wait)
	}
	c, err := dial(ctx)
	if err != nil {
		cancel()
		return nil, nil, errNoReply
	}
	conn, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		cancel()
		return nil, nil, errors.New("a delivery is no unix socket")
	}
	// The end of ctx, at its bound too, ends a read that waits.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	return conn, func() {
		stop()
		cancel()
		conn.Close()
	}, nil
}

// deliverPair delivers one end of a new connection to the server that dial
// reaches, with m, and returns the other end, on which the Linker calls the
// server. A refusal of the server is an error of the type refusal.
func deliverPair(ctx context.Context, wait time.Duration, dial func(context.Context) (net.Conn, error), m connectMsg) (net.Conn, error) {
	ours, theirs, err := connPair()
	if err != nil {
		return nil, err
	}
	defer theirs.Close()
	server, done, err := dialDelivery(ctx, wait, dial)
	if err == nil {
		defer done()
		var a accepted
		a, err = deliver(server, m, theirs)
		if err == nil && a.wire == wireFrames {
			err = errBrokenReply
		}
		if err == nil {
			err = switched(server)
		}
	}
	if err != nil {
		ours.Close()
		return nil, err
	}
	return ours, nil
}

// withFD calls f with the descriptor of c, which stays open until f returns.
func withFD(c net.Conn, f func(fd int)) error {
	u, ok := c.(*net.UnixConn)
	if !ok {
		return errors.New("the connection is no unix socket")
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return err
	}
	return raw.Control(func(s uintptr) { f(int(s)) })
}

// connPair returns the two ends of a new pair of connected sockets.
func connPair() (net.Conn, net.Conn, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	var conns [2]net.Conn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "pair")
		conn, ferr := net.FileConn(f)
		f.Close()
		conns[i], err = conn, cmp.Or(err, ferr)
	}
	if err != nil {
		for _, conn := range conns {
			if conn != nil {
				conn.Close()
			}
		}
		return nil, nil, err
	}
	return conns[0], conns[1], nil
}

// passConn is conn as the descriptor of it can be passed: a stillConn holds
// the socket that it wraps.
func passConn(conn net.Conn) net.Conn {
	if s, ok := conn.(*stillConn); ok {
		return s.Conn
	}
	return conn
}
