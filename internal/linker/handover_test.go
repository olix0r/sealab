package linker

// The stand-in for the sealab-tether's side of the hand-over of a caller's
// connection, and what the Linker offers and removes around it.

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// askForCaller connects to path as the sealab-tether of an attached task does,
// and sends Start.
func askForCaller(path string) (*net.UnixConn, error) {
	control, err := net.DialUnix("unixpacket", nil, &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		return nil, err
	}
	if _, err := control.Write([]byte{3}); err != nil {
		control.Close()
		return nil, err
	}
	return control, nil
}

// takeCaller reads what the Linker sends on control, Version 1, Caller with one
// descriptor and Done, and returns the caller's connection.
func takeCaller(control *net.UnixConn) (*net.UnixConn, error) {
	control.SetReadDeadline(time.Now().Add(10 * time.Second))
	var caller *net.UnixConn
	for _, want := range []byte{1, 6, 4} {
		buf, oob := make([]byte, 4096), make([]byte, unix.CmsgSpace(4))
		n, oobn, _, _, err := control.ReadMsgUnix(buf, oob)
		if err != nil {
			return nil, err
		}
		if n == 0 || buf[0] != want {
			return nil, fmt.Errorf("the record %q, want one of kind %d", buf[:n], want)
		}
		if want == 1 && (n != 5 || binary.BigEndian.Uint32(buf[1:5]) != 1) {
			return nil, fmt.Errorf("the version %q", buf[:n])
		}
		if want != 6 {
			continue
		}
		msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
		if err != nil || len(msgs) != 1 {
			return nil, fmt.Errorf("Caller with no descriptor: %v", err)
		}
		fds, err := unix.ParseUnixRights(&msgs[0])
		if err != nil || len(fds) != 1 {
			return nil, fmt.Errorf("Caller with no descriptor: %v", err)
		}
		f := os.NewFile(uintptr(fds[0]), "caller")
		conn, err := net.FileConn(f)
		f.Close()
		if err != nil {
			return nil, err
		}
		caller = conn.(*net.UnixConn)
	}
	control.SetReadDeadline(time.Time{})
	return caller, nil
}

// Each Linker hands an asking caller's connection to the tether, and the
// description of its task service says so.
func TestTheTaskServiceOffersTheAttachedCall(t *testing.T) {
	_, c, _ := runRig(t)
	var d map[string]any
	a := mustCall(t, c, http.MethodGet, "/"+TaskService, "")
	if err := json.Unmarshal(a.body, &d); err != nil {
		t.Fatal(err)
	}
	if d["attach"] != 1.0 {
		t.Errorf("the description says attach %v, want 1", d["attach"])
	}
}

// A Linker removes at its start the directory calls beside the root's socket,
// which v0.1.0-rc.4 made for its sockets and records.
func TestAStartRemovesTheDirectoryCallsOfRc4(t *testing.T) {
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) { c.SocketDir = sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	old := filepath.Join(sockets, "calls")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "0123.conns"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.restart(t, nil)
	if _, err := os.Lstat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after the start, %s: %v", old, err)
	}
}
