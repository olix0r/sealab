package service

import (
	"encoding/binary"
	"fmt"
	"io"
)

// The kinds of a frame in the answer of /sys/task/Run. The
// format is in docs/realm-contract.md, "A stream". FrameInput is no kind of that
// answer: it goes to the sealab-tether of an attached task, on the connection to
// its caller, with bytes of the task's standard input, and an empty one ends it.
const (
	FrameAlive  byte = 0
	FrameOutput byte = 1
	FrameLog    byte = 2
	FrameStatus byte = 3
	FrameError  byte = 4
	FrameInput  byte = 5
)

// MaxFrame bounds the payload of a frame, in bytes.
const MaxFrame = 1 << 20

// WriteFrame writes one frame: the kind, the length of the payload in four
// bytes with the high byte first, and the payload. It writes the frame with
// one call to w, so that a writer that is shared sees whole frames.
func WriteFrame(w io.Writer, kind byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("service: a frame of %d bytes is above %d", len(payload), MaxFrame)
	}
	b := make([]byte, 5, 5+len(payload))
	b[0] = kind
	binary.BigEndian.PutUint32(b[1:], uint32(len(payload)))
	_, err := w.Write(append(b, payload...))
	return err
}

// WriteErrorFrame writes an error frame whose payload is the JSON that
// WriteError writes for err.
func WriteErrorFrame(w io.Writer, err error) error {
	_, body := EncodeError(err)
	return WriteFrame(w, FrameError, body)
}

// ReadFrame reads the next frame. It returns io.EOF at a frame boundary, and
// io.ErrUnexpectedEOF for a header or a payload that ends short. A length
// above MaxFrame is an error, and ReadFrame reads no payload for it.
func ReadFrame(r io.Reader) (kind byte, payload []byte, err error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > MaxFrame {
		return 0, nil, fmt.Errorf("service: a frame of %d bytes is above %d", n, MaxFrame)
	}
	payload = make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	return h[0], payload, nil
}
