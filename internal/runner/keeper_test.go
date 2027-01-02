package runner_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/secrets"
)

// keeper is a server in Python, which the base image holds. It takes a
// connection as docs/reference/connect.md, "The server's side", says, and
// answers with the SHA-256 of its secret: the answer proves that the server has
// the secret, and does not hold it.
const keeper = `
import hashlib, http.server, json, os, socket, struct, threading

key = open("/secrets/key", "rb").read()

class Keeper(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *args):
        pass
    def answer(self, out):
        body = json.dumps(out).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def do_GET(self):
        self.answer({"service": "keeper", "description": "Keeps a key.", "endpoints": [{"name": "Use", "description": "Uses the key."}]})
    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length", 0)))
        self.answer({"used": hashlib.sha256(key).hexdigest()})

def serve(delivery):
    packet, fds, _, _ = socket.recv_fds(delivery, 16384, 1)
    if not packet or packet[0] != 1:
        return
    at, fields = 73, []
    for _ in range(5):
        size = struct.unpack_from(">H", packet, at)[0]
        fields.append(packet[at + 2:at + 2 + size])
        at += 2 + size
    conn = socket.socket(fileno=fds[0])
    conn.setblocking(True)
    delivery.sendall(bytes([2, 2, 0, 0]))
    if delivery.recv(16) != bytes([4]):
        return
    delivery.close()
    assert not fields[4], "the client sent bytes before its answer"
    Keeper(conn, "", None)

listener = socket.socket(socket.AF_UNIX, socket.SOCK_SEQPACKET)
listener.bind("/run/sealab/serve/keeper.sock")
os.chmod("/run/sealab/serve/keeper.sock", 0o666)
listener.listen(16)
while True:
    threading.Thread(target=serve, args=(listener.accept()[0],), daemon=True).start()
`

// keeperCaller calls the keeper, which can still be starting, and then looks for
// its secret in all that the task can read. The pattern does not match itself in
// the command line of the task.
const keeperCaller = `
i=0
until used=$(sealab service call /keeper/Use '{}' 2>&1) || [ $i -ge 60 ]; do i=$((i+1)); sleep 0.5; done
env=$(cat /proc/[0-9]*/environ 2>/dev/null | tr '\0' '\n' | grep -c "made-up-[0-9a-f]")
files=$(grep -rlsE "made-up-[0-9a-f]" / --exclude-dir=proc --exclude-dir=sys)
dir=$(ls -d /secrets 2>/dev/null)
store=$(sealab service call /sealab.secret/List '{}' 2>&1) && store="answered: $store"
jq -n --arg used "$used" --arg env "$env" --arg files "$files" --arg dir "$dir" --arg store "$store" '$ARGS.named'
`

// A task calls a service that runs outside its realm with a secret of the host.
// The service uses the secret, and the task gets the answer and cannot find the
// secret. This is why sealab has services: a task acts with a key that it never
// holds.
func TestCoreATaskUsesAServiceAndNeverHoldsItsSecret(t *testing.T) {
	key := bytes.Repeat([]byte{7}, secrets.KeySize)
	keyFile := filepath.Join(t.TempDir(), "store")
	if err := os.WriteFile(keyFile, key, 0o600); err != nil {
		t.Fatal(err)
	}
	h := newRebindHost(t, func(c *linker.Config) { c.SecretKey = keyFile })
	value := "made-up-" + hex.EncodeToString(randomBytes(t, 16))
	h.root.call(t, "Init of the store", "/sealab.secret/Init", jsonText(t, map[string]any{"key": key, "sealed": []byte("sealed")}), &struct{}{})
	h.root.call(t, "Set of the secret", "/sealab.secret/Set", jsonText(t, map[string]any{"name": "keeper/key", "value": []byte(value)}), &struct{}{})

	h.root.call(t, "New of the realm of the service", "/sys/realm/New", `{"name":"svc","images":{"base":"base"}}`, &struct{}{})
	h.root.call(t, "NewDaemon", "/sys/task/NewDaemon", jsonText(t, map[string]any{
		"name": "keeper", "realm": "svc", "image": "base", "serve": []string{"keeper"},
		"args": []string{"python3", "-c", keeper}, "secrets": []string{"key=keeper/key"},
	}), &struct{}{})
	h.root.call(t, "Bind of the service at the root", "/sys/realm/Bind", `{"bind":{"/keeper":"./svc/keeper"}}`, &struct{}{})
	h.root.call(t, "New of the realm of the task", "/sys/realm/New", `{"name":"work","bind":["/keeper"],"images":{"base":"base"}}`, &struct{}{})

	output := h.run(t, "the call", "work", "sh", "-c", keeperCaller)
	var saw struct{ Used, Env, Files, Dir, Store string }
	if err := json.Unmarshal([]byte(output), &saw); err != nil {
		t.Fatalf("the task prints %q: %v", output, err)
	}
	sum := sha256.Sum256([]byte(value))
	if !strings.Contains(saw.Used, hex.EncodeToString(sum[:])) {
		t.Errorf("the call of the service gives %q, and not the answer that the secret makes", saw.Used)
	}
	if saw.Env != "0" || saw.Files != "" || saw.Dir != "" {
		t.Errorf("the task finds the secret: %s lines of the environment, the files %q, the directory %q", saw.Env, saw.Files, saw.Dir)
	}
	if !strings.Contains(saw.Store, "not_found") {
		t.Errorf("a call of the store of secrets from the task gives %q, and not not_found", saw.Store)
	}
	if strings.Contains(output, value) {
		t.Error("the output of the task holds the secret")
	}
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
