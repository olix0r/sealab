package connectclient

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"

	"tangled.org/olix0r.net/sealab/service"
)

// MaxStart bounds the start object of a task's connection, its newline
// included.
const MaxStart = 1 << 20

// Run is a task's connection: the frames of its standard streams both ways.
type Run struct {
	// ID is the task's id.
	ID   string
	conn *Conn
	stop func() bool
}

// Run asks for path, the Run of the task service, and sends start, the start
// object with its newline, right after the head. The end of ctx closes the
// connection, which ends the task. An error before the switch means that no
// task ran; a refusal is a *Refusal.
func (c *Client) Run(ctx context.Context, path string, start []byte) (*Run, error) {
	if len(start) > MaxStart {
		return nil, &Refusal{http.StatusBadRequest, &service.Error{Code: service.InvalidArgument,
			Message: fmt.Sprintf("the start object is above %d bytes", MaxStart)}}
	}
	conn, err := c.ask(ctx, path, start)
	if err != nil {
		return nil, err
	}
	if conn.Wire != WireFrames {
		conn.Close()
		return nil, fmt.Errorf("the name %s gives %s, and not the frames of a task", path, conn.Wire)
	}
	return &Run{ID: conn.TaskID, conn: conn, stop: context.AfterFunc(ctx, func() { conn.Close() })}, nil
}

// Next returns the next frame of the answer: output, log, status or error. It
// skips a frame of kind alive, and closes the connection on a kind that the
// answer does not have.
func (r *Run) Next() (kind byte, payload []byte, err error) {
	for {
		kind, payload, err = service.ReadFrame(r.conn)
		switch {
		case err != nil:
			return 0, nil, err
		case kind == service.FrameAlive:
			continue
		case kind == service.FrameOutput, kind == service.FrameLog, kind == service.FrameStatus, kind == service.FrameError:
			return kind, payload, nil
		}
		r.Close()
		return 0, nil, fmt.Errorf("a frame of the unknown kind %d", kind)
	}
}

// SendInput sends input as SendInput does, on the task's connection.
func (r *Run) SendInput(input io.Reader) { SendInput(r.conn, input) }

// Close closes the connection.
func (r *Run) Close() error {
	r.stop()
	return r.conn.Close()
}

// SendInput sends input, which is nil for none, to conn as frames of input, and
// the empty frame at its end. A read that fails closes conn, which ends the
// task: an empty frame would tell it that its input is whole.
func SendInput(conn net.Conn, input io.Reader) {
	buf := make([]byte, 32<<10)
	for input != nil {
		n, err := input.Read(buf)
		if n > 0 && service.WriteFrame(conn, service.FrameInput, buf[:n]) != nil {
			return
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			conn.Close()
			return
		}
	}
	service.WriteFrame(conn, service.FrameInput, nil)
}
