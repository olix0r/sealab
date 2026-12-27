package sealab

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// The Linker writes a rest to the server as the caller sent it. http.server
// splits the request line at the bytes 0x85 and 0xA0, which UTF-8 has in "Å"
// and "à".
func TestARestWithBytesOutsideASCII(t *testing.T) {
	s := serve(t, "")
	for rest, want := range map[string]string{
		"100":                    "100",
		"1/é|{x}":                "1/é|{x}",
		"\u00c5/\u00e0?q=\u00e0": "\u00c5/\u00e0",
	} {
		conn, err := net.Dial("unix", s.socket)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		io.WriteString(conn, "POST /graph/Rest/"+rest+" HTTP/1.1\r\nHost: sealab\r\nSealab-Realm: /\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}")
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("POST %q: %v: %s", rest, err, s.log())
		}
		var got struct{ Rest string }
		body, _ := io.ReadAll(resp.Body)
		json.Unmarshal(body, &got)
		conn.Close()
		if resp.StatusCode != 200 || got.Rest != want {
			t.Errorf("POST %q: %d %s, want %s", rest, resp.StatusCode, body, want)
		}
	}
}
