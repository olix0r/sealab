package servicetest

import (
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// slowStart is a connection whose first write waits, so that the client of
// HTTP/2 on it is not ready while more requests come.
type slowStart struct {
	net.Conn
	once sync.Once
}

func (c *slowStart) Write(p []byte) (int, error) {
	c.once.Do(func() { time.Sleep(100 * time.Millisecond) })
	return c.Conn.Write(p)
}

// A request that comes while the one connection of H2Client is not ready waits
// for it, and does not dial.
func TestTheRequestsOfH2ClientWaitForItsOneConnection(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{Protocols: protocols, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	c := H2Client(&slowStart{Conn: conn})
	var requests sync.WaitGroup
	for range 8 {
		requests.Go(func() {
			resp, err := c.Get("http://sealab/")
			if err != nil {
				t.Error(err)
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		})
	}
	requests.Wait()
}
