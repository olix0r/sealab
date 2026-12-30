#!/bin/sh
# The cost of the way through the gate, as a task measures it: one stream,
# and 2,000 short connections, each to a listener of the host.
#
#   tests/host/cost.sh TETHER IMAGE
#
# TETHER is the path of a release binary. IMAGE is an image that podman
# holds, with python3. The host holds podman, ip and nft. The script run.sh
# beside this one starts the container, and needs XDG_RUNTIME_DIR.
#
# The script asks nothing of the layout of the network, so it measures the
# binary of any commit: run it once with each of two binaries, and compare.
# It needs port 28490 of the host, or the port that TETHER_TEST_PORT_COST
# names. A listener in a container on the host's network holds it on
# 127.0.0.1.
#
# It prints two lines "cost: ...", and exits 1 when a transfer fails:
#
#   cost: stream 1024 MiB in SECONDS s, RATE MiB/s
#   cost: short 2000 connections in SECONDS s, mean MICROSECONDS us, FAILED failed

set -u

if [ $# -ne 2 ]; then
    echo "usage: $0 TETHER IMAGE" >&2
    exit 2
fi
export TETHER="$1"
IMAGE=$2
HERE=$(dirname "$0")
export TETHER_RUN_TAG=cost-$$
WORK=$(mktemp -d)
PORT=${TETHER_TEST_PORT_COST:-28490}
LISTENER="tethercost-listener-$$"
trap 'podman rm -f "$LISTENER" "tethercost-task-$$" >/dev/null 2>&1; rm -rf "$WORK"' EXIT

# The listener of the host. The word "big" gets 1 GiB, and each other word
# gets "pong".
podman run -d --rm --network=host --name "$LISTENER" "$IMAGE" python3 -c '
import socket, sys, threading

def serve(c):
    try:
        if c.recv(64) == b"big":
            block = bytes(1 << 20)
            for _ in range(1024):
                c.sendall(block)
        else:
            c.sendall(b"pong")
    except OSError:
        pass
    c.close()

s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1])))
s.listen(1024)
print("ready", flush=True)
while True:
    c, _ = s.accept()
    threading.Thread(target=serve, args=(c,), daemon=True).start()
' "$PORT" >/dev/null 2>"$WORK/listener.err"
tries=0
until podman logs "$LISTENER" 2>/dev/null | grep -q ready || [ "$tries" -ge 50 ]; do
    tries=$((tries + 1))
    sleep 0.2
done

PROBE=$(cat <<'PY'
import socket, sys, time
to = ("10.255.255.1", int(sys.argv[1]))

began = time.monotonic()
c = socket.create_connection(to, timeout=60)
c.sendall(b"big")
got = 0
while True:
    data = c.recv(1 << 20)
    if not data:
        break
    got += len(data)
took = time.monotonic() - began
print("cost: stream %d MiB in %.2f s, %.0f MiB/s" % (got >> 20, took, (got >> 20) / took), flush=True)
c.close()

failed = 0
began = time.monotonic()
for _ in range(2000):
    try:
        c = socket.create_connection(to, timeout=10)
        c.sendall(b"ping")
        failed += c.recv(64) != b"pong"
        c.close()
    except OSError:
        failed += 1
took = time.monotonic() - began
print("cost: short 2000 connections in %.2f s, mean %d us, %d failed" % (took, took / 2000 * 1e6, failed), flush=True)
sys.exit(1 if failed or got != 1 << 30 else 0)
PY
)

sh "$HERE/run.sh" --allow "out tcp to host:$PORT" -- \
    podman run --rm --name "tethercost-task-$$" "$IMAGE" python3 -c "$PROBE" "$PORT" \
    2>"$WORK/task.err" </dev/null
status=$?
[ "$status" -eq 0 ] || echo "cost: the run exits $status; standard error: $(tail -n 5 "$WORK/task.err" | tr '\n' ' ')"
exit "$status"
