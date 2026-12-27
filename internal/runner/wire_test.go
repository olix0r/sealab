package runner

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/godbus/dbus/v5"
)

// wireBus stands in for the user manager's bus. It answers what a Start asks
// of systemd, and keeps each StartTransientUnit as it came over the socket, so
// that a test holds the whole call: every property and every descriptor.
type wireBus struct {
	mu    sync.Mutex
	calls []wireCall
	files []*os.File
}

// wireCall is one StartTransientUnit.
type wireCall struct {
	unit, mode string
	props      [][]any
	aux        [][]any
}

// prop returns the value of the property name of props, or nil.
func prop(props [][]any, name string) any {
	for _, p := range props {
		if p[0] == name {
			return p[1].(dbus.Variant).Value()
		}
	}
	return nil
}

// newWireBus returns the bus and a Systemd that speaks to it.
func newWireBus(t *testing.T) (*wireBus, *Systemd) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "bus")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	b := &wireBus{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := l.AcceptUnix()
		if err != nil {
			return
		}
		defer conn.Close()
		if err := b.serve(conn); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
			t.Errorf("the stand-in bus: %v", err)
		}
	}()
	conn, err := dbus.Connect("unix:path=" + sock)
	if err != nil {
		l.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		l.Close()
		<-done
		for _, f := range b.files {
			f.Close()
		}
	})
	return b, &Systemd{conn: conn, Cgroup: DefaultCgroup}
}

func (b *wireBus) serve(conn *net.UnixConn) error {
	var buf []byte
	var fds []int
	read := func() error {
		p, oob := make([]byte, 64<<10), make([]byte, 4<<10)
		n, oobn, _, _, err := conn.ReadMsgUnix(p, oob)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.EOF
		}
		buf = append(buf, p[:n]...)
		msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			return err
		}
		for _, m := range msgs {
			got, err := syscall.ParseUnixRights(&m)
			if err != nil {
				return err
			}
			fds = append(fds, got...)
		}
		return nil
	}
	for authed := false; !authed; {
		line, rest, ok := bytes.Cut(buf, []byte("\r\n"))
		if !ok {
			if err := read(); err != nil {
				return err
			}
			continue
		}
		buf = rest
		var answer string
		switch s := strings.TrimPrefix(string(line), "\x00"); {
		case s == "AUTH":
			answer = "REJECTED EXTERNAL"
		case strings.HasPrefix(s, "AUTH "):
			answer = "OK 00000000000000000000000000000000"
		case s == "NEGOTIATE_UNIX_FD":
			answer = "AGREE_UNIX_FD"
		case s == "BEGIN":
			authed = true
			continue
		default:
			return fmt.Errorf("the line %q", s)
		}
		if _, err := conn.Write([]byte(answer + "\r\n")); err != nil {
			return err
		}
	}
	for {
		size := 16
		if len(buf) >= 16 {
			order := binary.ByteOrder(binary.LittleEndian)
			if buf[0] == 'B' {
				order = binary.BigEndian
			}
			size += (int(order.Uint32(buf[12:])) + 7) / 8 * 8
			size += int(order.Uint32(buf[4:]))
		}
		if len(buf) < 16 || len(buf) < size {
			if err := read(); err != nil {
				return err
			}
			continue
		}
		msg, err := dbus.DecodeMessageWithFDs(bytes.NewReader(buf[:size]), fds)
		if err != nil {
			return err
		}
		buf = buf[size:]
		if n, ok := msg.Headers[dbus.FieldUnixFDs]; ok {
			count := int(n.Value().(uint32))
			b.mu.Lock()
			for _, fd := range fds[:count] {
				b.files = append(b.files, os.NewFile(uintptr(fd), "received"))
			}
			b.mu.Unlock()
			fds = fds[count:]
		}
		if err := b.answer(conn, msg); err != nil {
			return err
		}
	}
}

func (b *wireBus) answer(conn *net.UnixConn, msg *dbus.Message) error {
	var body []any
	switch member := msg.Headers[dbus.FieldMember].Value(); member {
	case "Hello":
		body = []any{":1.1"}
	case "ListUnitsByPatterns":
		body = []any{[]listedUnit{}}
	case "StopUnit":
		body = []any{dbus.ObjectPath("/job/2")}
	case "StartTransientUnit":
		b.mu.Lock()
		b.calls = append(b.calls, wireCall{msg.Body[0].(string), msg.Body[1].(string), msg.Body[2].([][]any), msg.Body[3].([][]any)})
		b.mu.Unlock()
		body = []any{dbus.ObjectPath("/job/1")}
	default:
		return fmt.Errorf("a call of %v", member)
	}
	reply := &dbus.Message{
		Type: dbus.TypeMethodReply,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldReplySerial: dbus.MakeVariant(msg.Serial()),
			dbus.FieldSignature:   dbus.MakeVariant(dbus.SignatureOf(body...)),
		},
		Body: body,
	}
	var out bytes.Buffer
	if err := reply.EncodeTo(&out, binary.LittleEndian); err != nil {
		return err
	}
	// The serial of a message is at the byte 8, and a reply has one too.
	raw := out.Bytes()
	binary.LittleEndian.PutUint32(raw[8:], 1)
	_, err := conn.Write(raw)
	return err
}

// render writes the calls as text, one line for each property. A descriptor is
// the file that it is open on, with each path of replace, and each pipe by the
// order in which the calls first name it, so that a pipe that two units share
// reads as one.
func (b *wireBus) render(t *testing.T, replace ...string) string {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	pipes := map[string]int{}
	value := func(v dbus.Variant) string {
		if fd, ok := v.Value().(dbus.UnixFD); ok {
			to, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(to, "pipe:") {
				if pipes[to] == 0 {
					pipes[to] = len(pipes) + 1
				}
				to = fmt.Sprintf("pipe %d", pipes[to])
			}
			return "h " + to
		}
		var j bytes.Buffer
		enc := json.NewEncoder(&j)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v.Value()); err != nil {
			t.Fatal(err)
		}
		return v.Signature().String() + " " + strings.TrimSuffix(j.String(), "\n")
	}
	var out strings.Builder
	for _, c := range b.calls {
		fmt.Fprintf(&out, "StartTransientUnit %s %s\n", c.unit, c.mode)
		for _, p := range c.props {
			fmt.Fprintf(&out, "  %s %s\n", p[0], value(p[1].(dbus.Variant)))
		}
		fmt.Fprintf(&out, "  auxiliary units: %d\n", len(c.aux))
		for _, a := range c.aux {
			fmt.Fprintf(&out, "  auxiliary %s\n", a[0])
			for _, p := range a[1].([][]any) {
				fmt.Fprintf(&out, "    %s %s\n", p[0], value(p[1].(dbus.Variant)))
			}
		}
	}
	return strings.NewReplacer(replace...).Replace(out.String())
}
