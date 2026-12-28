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
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/godbus/dbus/v5"
)

// wireBus stands in for the user manager's bus. It answers what a Start, a
// stop, a listing and a Usage ask of systemd, and keeps each StartTransientUnit
// as it came over the socket, so that a test holds the whole call: every
// property and every descriptor. A test sets the units that a listing gives,
// and sends their signals.
type wireBus struct {
	mu    sync.Mutex
	calls []wireCall
	files []*os.File
	sock  string
	units []listedUnit
	// lists counts the listings of units, and stops names each StopUnit.
	lists int
	stops []string
	// subscribed holds the connections that called Subscribe, which get
	// the signals. wmu keeps each message whole on its connection.
	subscribed []*net.UnixConn
	// closed counts the connections that have ended.
	closed int
	// before, when set, runs before the reply of each call, with its
	// member. A listing is then made, and the counts of seen hold the call.
	before func(member string)
	// held, when set, is asked for each call, with its member. The reply of
	// a call for which it returns a channel goes out when that channel
	// closes, and the bus answers other calls until then.
	held func(member string) <-chan struct{}
	// gets names the property of each Get but the one of Sync's mark.
	gets []string
	// cgroup is the control group of the manager. ends holds the
	// ExecMainCode and the ExecMainStatus of each unit, by its object path.
	cgroup string
	ends   map[dbus.ObjectPath][2]int32
	conns  []*net.UnixConn
	wmu    sync.Mutex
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
	b := &wireBus{sock: sock}
	done := make(chan struct{})
	var served sync.WaitGroup
	go func() {
		defer close(done)
		defer served.Wait()
		for {
			conn, err := l.AcceptUnix()
			if err != nil {
				return
			}
			b.mu.Lock()
			b.conns = append(b.conns, conn)
			b.mu.Unlock()
			served.Add(1)
			go func() {
				defer served.Done()
				defer conn.Close()
				defer func() {
					b.mu.Lock()
					defer b.mu.Unlock()
					b.closed++
				}()
				err := b.serve(conn)
				if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) && !errors.Is(err, net.ErrClosed) && !errors.Is(err, syscall.EPIPE) {
					t.Errorf("the stand-in bus: %v", err)
				}
			}()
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
		b.mu.Lock()
		for _, c := range b.conns {
			c.Close()
		}
		b.mu.Unlock()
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
	member, _ := msg.Headers[dbus.FieldMember].Value().(string)
	switch member {
	case "Hello":
		body = []any{":1.1"}
	case "ListUnitsByPatterns":
		b.mu.Lock()
		b.lists++
		listed := []listedUnit{}
		for _, u := range b.units {
			for _, p := range msg.Body[1].([]string) {
				if ok, _ := path.Match(p, u.Name); ok {
					listed = append(listed, u)
					break
				}
			}
		}
		b.mu.Unlock()
		body = []any{listed}
	case "StopUnit":
		b.mu.Lock()
		b.stops = append(b.stops, msg.Body[0].(string))
		b.mu.Unlock()
		body = []any{dbus.ObjectPath("/job/2")}
	case "AddMatch", "ResetFailedUnit":
	case "Subscribe":
		b.mu.Lock()
		b.subscribed = append(b.subscribed, conn)
		b.mu.Unlock()
	case "Get":
		body = []any{b.get(msg)}
	case "StartTransientUnit":
		b.mu.Lock()
		b.calls = append(b.calls, wireCall{msg.Body[0].(string), msg.Body[1].(string), msg.Body[2].([][]any), msg.Body[3].([][]any)})
		b.mu.Unlock()
		body = []any{dbus.ObjectPath("/job/1")}
	default:
		return fmt.Errorf("a call of %v", member)
	}
	b.mu.Lock()
	before, held := b.before, b.held
	b.mu.Unlock()
	if before != nil {
		before(member)
	}
	reply := &dbus.Message{
		Type:    dbus.TypeMethodReply,
		Headers: map[dbus.HeaderField]dbus.Variant{dbus.FieldReplySerial: dbus.MakeVariant(msg.Serial())},
		Body:    body,
	}
	if len(body) > 0 {
		reply.Headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(body...))
	}
	if held != nil {
		if release := held(member); release != nil {
			go func() {
				<-release
				b.send(conn, reply)
			}()
			return nil
		}
	}
	return b.send(conn, reply)
}

// get answers one Get of a property.
func (b *wireBus) get(msg *dbus.Message) dbus.Variant {
	property := msg.Body[1].(string)
	if property == "Version" {
		return dbus.MakeVariant("259")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gets = append(b.gets, property)
	end := b.ends[msg.Headers[dbus.FieldPath].Value().(dbus.ObjectPath)]
	switch property {
	case "ControlGroup":
		return dbus.MakeVariant(b.cgroup)
	case "CPUUsageNSec":
		return dbus.MakeVariant(uint64(1000))
	case "ExecMainCode":
		return dbus.MakeVariant(end[0])
	case "ExecMainStatus":
		return dbus.MakeVariant(end[1])
	}
	return dbus.MakeVariant("")
}

// asked returns the count of Gets since the last asked.
func (b *wireBus) asked() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(b.gets)
	b.gets = nil
	return n
}

func (b *wireBus) send(conn *net.UnixConn, msg *dbus.Message) error {
	var out bytes.Buffer
	if err := msg.EncodeTo(&out, binary.LittleEndian); err != nil {
		return err
	}
	// The serial of a message is at the byte 8, and each message has one.
	raw := out.Bytes()
	binary.LittleEndian.PutUint32(raw[8:], 1)
	b.wmu.Lock()
	defer b.wmu.Unlock()
	_, err := conn.Write(raw)
	return err
}

// changes sets the units that a listing gives, and then sends the signal of a
// change of unit to each subscriber.
func (b *wireBus) changes(unit string, units ...listedUnit) {
	var name strings.Builder
	for _, c := range []byte(unit) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			name.WriteByte(c)
		} else {
			fmt.Fprintf(&name, "_%02x", c)
		}
	}
	body := []any{"org.freedesktop.systemd1.Unit", map[string]dbus.Variant{"ActiveState": dbus.MakeVariant("inactive")}, []string{}}
	msg := &dbus.Message{
		Type: dbus.TypeSignal,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldPath:      dbus.MakeVariant(dbus.ObjectPath(unitPathPrefix + name.String())),
			dbus.FieldInterface: dbus.MakeVariant(propertiesInterface),
			dbus.FieldMember:    dbus.MakeVariant("PropertiesChanged"),
			dbus.FieldSignature: dbus.MakeVariant(dbus.SignatureOf(body...)),
		},
		Body: body,
	}
	b.set(units...)
	b.mu.Lock()
	to := slices.Clone(b.subscribed)
	b.mu.Unlock()
	for _, conn := range to {
		// A connection that has closed gets no signal.
		b.send(conn, msg)
	}
}

// set sets the units that a listing gives.
func (b *wireBus) set(units ...listedUnit) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.units = units
}

// setCgroup sets the control group of the manager.
func (b *wireBus) setCgroup(group string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cgroup = group
}

// setEnd sets the ExecMainCode and the ExecMainStatus of the unit at path.
func (b *wireBus) setEnd(path dbus.ObjectPath, code, status int32) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ends == nil {
		b.ends = map[dbus.ObjectPath][2]int32{}
	}
	b.ends[path] = [2]int32{code, status}
}

// seen returns the counts of the listings, the StopUnits and the subscribers.
func (b *wireBus) seen() (lists, stops, subscribed int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lists, len(b.stops), len(b.subscribed)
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
