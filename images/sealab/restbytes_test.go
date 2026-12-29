package sealab

import (
	"io"
	"testing"
)

// The Linker gives the rest of CONNECT, and the client writes the path of its
// request, as the caller has it. http.server splits the request line at the
// bytes 0x85 and 0xA0, which UTF-8 has in "Å" and "à".
func TestARestWithBytesOutsideASCII(t *testing.T) {
	s := serve(t, "")
	for rest, want := range map[string]string{
		"100":                    "100",
		"1/é|{x}":                "1/é|{x}",
		"\u00c5/\u00e0?q=\u00e0": "\u00c5/\u00e0",
	} {
		d := deliver(t, s, record{}).switched()
		io.WriteString(d.client, "POST /Rest/"+rest+" HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}")
		if status, _, body := d.response(); status != 200 || decode(t, body)["rest"] != want {
			t.Errorf("POST %q: %d %s, want %s: %s", rest, status, body, want, s.log())
		}
	}
	d := deliver(t, s, record{rest: "/Rest/\u00c5"}).switched()
	if status, body := d.do("POST", "/\u00e0", "{}"); status != 200 || decode(t, body)["rest"] != "\u00c5/\u00e0" {
		t.Errorf("a rest of CONNECT: %d %s", status, body)
	}
}
