package connectclient

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

// The values of Sealab-Wire.
const (
	WireH2C    = "h2c"
	WireHTTP1  = "http/1.1"
	WireFrames = "frames"
)

const (
	upgrade = "sealab-connect/1"
	// maxPath bounds the path of an ask.
	maxPath = 1024
	// maxHead bounds the head of the answer to an ask.
	maxHead = 8 << 10
)

// Conn is a connection that switched. Its first bytes are those that came
// after the head of the 101.
type Conn struct {
	net.Conn
	// Wire is the value of Sealab-Wire.
	Wire string
	// TaskID is the value of Task-Id, or empty.
	TaskID string
	r      *bufio.Reader
}

func (c *Conn) Read(p []byte) (int, error) { return c.r.Read(p) }

// badPath says why path is no path of an ask, or "".
func badPath(path string) string {
	below, ok := strings.CutPrefix(path, "/")
	switch {
	case !ok || len(path) > maxPath:
		return fmt.Sprintf("a path starts with \"/\" and has at most %d bytes", maxPath)
	case strings.ContainsFunc(path, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '?' || r == '%' || r == '#' }):
		return "a path has no space, control character, query or escape"
	}
	for part := range strings.SplitSeq(below, "/") {
		if part == "" || part == "." || part == ".." {
			return "a part of a path is not empty, \".\" or \"..\""
		}
	}
	return ""
}

// headLimit bounds the head of an answer, and then passes each byte.
type headLimit struct {
	r    io.Reader
	left int
	done bool
}

func (h *headLimit) Read(p []byte) (int, error) {
	if h.done {
		return h.r.Read(p)
	}
	if h.left <= 0 {
		return 0, fmt.Errorf("the head of the answer is above %d bytes", maxHead)
	}
	n, err := h.r.Read(p[:min(len(p), h.left)])
	h.left -= n
	return n, err
}

// ask asks for path, with early after the head. It returns the connection of a
// 101, or a *Refusal. The end of ctx ends the ask; it does not end the
// connection.
func (c *Client) ask(ctx context.Context, path string, early []byte) (_ *Conn, err error) {
	if why := badPath(path); why != "" {
		return nil, &Refusal{http.StatusBadRequest, &service.Error{Code: service.InvalidArgument, Message: why}}
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", c.socket)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer func() {
		if !stop() && err == nil {
			err = ctx.Err()
		}
		if err != nil {
			conn.Close()
			if ctx.Err() != nil {
				err = ctx.Err()
			}
		}
	}()
	var head bytes.Buffer
	fmt.Fprintf(&head, "GET %s HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade\r\nUpgrade: %s\r\n", path, upgrade)
	if c.traceParent != "" {
		fmt.Fprintf(&head, "%s: %s\r\n", service.TraceHeader, c.traceParent)
	}
	head.WriteString("\r\n")
	head.Write(early)
	// The write runs beside the read: a refusal can come before the Linker
	// takes each byte, and a refused write then says less than the refusal.
	wrote := make(chan error, 1)
	go func() {
		_, werr := conn.Write(head.Bytes())
		wrote <- werr
	}()
	limit := &headLimit{r: conn, left: maxHead}
	br := bufio.NewReader(limit)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		return nil, fmt.Errorf("the socket %s gives no answer to the ask for %s: %w", c.socket, path, err)
	}
	limit.done = true
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, MaxErrorBody))
		if e := DecodeError(body); e != nil && resp.StatusCode >= 400 {
			return nil, &Refusal{resp.StatusCode, e}
		}
		return nil, fmt.Errorf("the socket %s answered the ask for %s with %d, and no connect/v1 switch or refusal", c.socket, path, resp.StatusCode)
	}
	out := &Conn{Conn: conn, Wire: resp.Header.Get("Sealab-Wire"), TaskID: resp.Header.Get("Task-Id"), r: br}
	if resp.Header.Get("Upgrade") != upgrade || out.Wire != WireH2C && out.Wire != WireHTTP1 && out.Wire != WireFrames {
		return nil, fmt.Errorf("the socket %s switched to a protocol that connect/v1 does not have", c.socket)
	}
	if err := <-wrote; err != nil {
		return nil, err
	}
	return out, nil
}

func readCloser(b []byte) io.ReadCloser { return io.NopCloser(bytes.NewReader(b)) }
