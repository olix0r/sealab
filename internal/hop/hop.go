// Package hop handles the headers of HTTP/1.1 that describe one hop and not
// the message. A component that passes a message on, such as the Linker or
// the inference service, frames each hop anew, so none of these headers
// passes in either direction.
package hop

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/textproto"
	"strings"
)

// Headers lists the headers that describe one hop and not the message, as
// RFC 9110, "Connection", names them, with Proxy-Connection and Keep-Alive.
// Each header that a Connection header names is hop-by-hop too.
var Headers = []string{
	"Connection",
	"Proxy-Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Te",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

// Remove removes from h every hop-by-hop header and every header that a
// Connection header of h names.
//
// http.ReadResponse deletes a Connection header that holds "close" before a
// caller sees it, so Remove alone misses the headers that such a header
// names in an answer. Recorder finds them.
func Remove(h http.Header) {
	for _, v := range h.Values("Connection") {
		for name := range strings.SplitSeq(v, ",") {
			if name = textproto.TrimString(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range Headers {
		h.Del(name)
	}
}

// Recorder keeps the bytes that the head of an answer arrives in, so that a
// caller can read which headers its Connection header names, and it bounds
// them. After Done, it passes bytes through and keeps none.
//
// It is not safe for concurrent use. One reader at a time reads it, and the
// caller calls Connection and Done when that reader has read the head and
// before the body is read.
type Recorder struct {
	src  io.Reader
	max  int
	buf  []byte
	over bool
}

// NewRecorder returns a Recorder of src that keeps at most max bytes. A Read
// beyond max fails with ErrHeadTooLarge.
func NewRecorder(src io.Reader, max int) *Recorder {
	return &Recorder{src: src, max: max}
}

// ErrHeadTooLarge is the error of a Read beyond the bound of a Recorder.
var ErrHeadTooLarge = errors.New("the head of the answer is too large")

func (h *Recorder) Read(p []byte) (int, error) {
	if h.over {
		return h.src.Read(p)
	}
	if len(h.buf) >= h.max {
		return 0, ErrHeadTooLarge
	}
	if len(p) > h.max-len(h.buf) {
		p = p[:h.max-len(h.buf)]
	}
	n, err := h.src.Read(p)
	h.buf = append(h.buf, p[:n]...)
	return n, err
}

// Done ends the recording and drops the kept bytes.
func (h *Recorder) Done() { h.over, h.buf = true, nil }

// Connection returns the names that the Connection headers of the final head
// list, after skipped heads of 1xx answers. The kept bytes hold each 1xx head,
// then the final head, then perhaps a part of the body. They are read again
// with textproto.Reader, as http.ReadResponse read them, so that a field folded
// over several lines gives the same names here as there. It reports false when
// the heads cannot be read again, and the caller then cannot know which
// headers to remove.
func (h *Recorder) Connection(skipped int) ([]string, bool) {
	tp := textproto.NewReader(bufio.NewReader(bytes.NewReader(h.buf)))
	var fields textproto.MIMEHeader
	for range skipped + 1 {
		if _, err := tp.ReadLine(); err != nil {
			return nil, false
		}
		var err error
		if fields, err = tp.ReadMIMEHeader(); err != nil {
			return nil, false
		}
	}
	var names []string
	for _, v := range fields["Connection"] {
		for token := range strings.SplitSeq(v, ",") {
			if token = textproto.TrimString(token); token != "" {
				names = append(names, token)
			}
		}
	}
	return names, true
}
