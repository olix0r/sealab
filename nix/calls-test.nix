# The measures of a task's calls through its tether, on one machine of NixOS:
# docs/notes/calls-proto.md. The Linker runs with calls, so a task has two
# roads to one model service: `main`, the call on the task's one socket, which
# the Linker relays, and `branch`, the call on the socket of the name, which
# the tether hands to the service. The model is a stand-in: it speaks the
# Messages protocol, states fixed counts, and streams for as long, or as much,
# as the last message asks.
#
# `nix build -L .#checks.x86_64-linux.calls` runs it, and needs KVM. Each
# measure is a line of the log that starts with MEASURE.
{ self, pkgs }:
let
  packages = self.packages.${pkgs.stdenv.hostPlatform.system};

  model = pkgs.writeScript "stand-in-model" ''
    #!${pkgs.python3}/bin/python3 -I
    import json, socketserver, sys, time
    from http.server import BaseHTTPRequestHandler

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def address_string(self):
            return "unix"

        def log_message(self, *args):
            pass

        def body(self):
            if "chunked" not in self.headers.get("transfer-encoding", ""):
                return self.rfile.read(int(self.headers.get("content-length", 0)))
            data = b""
            while True:
                size = int(self.rfile.readline().split(b";")[0], 16)
                data += self.rfile.read(size)
                self.rfile.readline()
                if size == 0:
                    return data

        def event(self, name, data):
            data["type"] = name
            text = ("event: %s\ndata: %s\n\n" % (name, json.dumps(data))).encode()
            self.wfile.write(b"%x\r\n" % len(text) + text + b"\r\n")

        def do_POST(self):
            last = json.loads(self.body())["messages"][-1]["content"]
            asked = dict(word.split("=") for word in last.split() if "=" in word)
            self.send_response(200)
            self.send_header("content-type", "text/event-stream")
            self.send_header("transfer-encoding", "chunked")
            self.end_headers()
            usage = {"input_tokens": 11, "output_tokens": 1}
            self.event("message_start", {"message": {"id": "msg_1", "role": "assistant", "model": "stand-in-1", "content": [], "usage": usage}})
            self.event("content_block_start", {"index": 0, "content_block": {"type": "text", "text": ""}})
            delta = lambda text: self.event("content_block_delta", {"index": 0, "delta": {"type": "text_delta", "text": text}})
            if "seconds" in asked:
                for _ in range(int(asked["seconds"])):
                    delta("x")
                    time.sleep(1)
            elif "bytes" in asked:
                text = "x" * 65000
                for _ in range(int(asked["bytes"]) // len(text) + 1):
                    delta(text)
            else:
                delta("x")
            self.event("content_block_stop", {"index": 0})
            self.event("message_delta", {"delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": 7}})
            self.event("message_stop", {})
            self.wfile.write(b"0\r\n\r\n")

    class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
        daemon_threads = True

    Server(sys.argv[sys.argv.index("--host") + 1], Handler).serve_forever()
  '';

  modelImage = pkgs.dockerTools.streamLayeredImage {
    name = "localhost/calls-model";
    tag = "dev";
    config.Entrypoint = [
      "${packages.sealab-svc-llama}/bin/sealab-svc-llama"
      "--server"
      "${model}"
    ];
  };

  # What a task runs: `client MODE ARG...`.
  client = pkgs.writeText "client.py" ''
    import http.client, json, os, socket, statistics, sys, threading, time

    ROADS = {
        "main": ("/run/sealab/sealab.sock", "/model/Messages"),
        "branch": ("/run/sealab/call/model.sock", "/Messages"),
    }

    class Unix(http.client.HTTPConnection):
        def __init__(self, path):
            super().__init__("sealab", timeout=600)
            self.path = path

        def connect(self):
            self.sock = socket.socket(socket.AF_UNIX)
            self.sock.connect(self.path)

    def call(road, text="hi"):
        path, url = ROADS[road]
        body = {"model": "stand-in-1", "max_tokens": 8, "stream": True, "messages": [{"role": "user", "content": text}]}
        conn = Unix(path)
        conn.request("POST", url, json.dumps(body), {"content-type": "application/json", "connection": "close"})
        answer = conn.getresponse()
        if answer.status != 200:
            raise SystemExit("%s: %d %s" % (road, answer.status, answer.read()))
        return answer

    def ready(road):
        for _ in range(500):
            if os.path.exists(ROADS[road][0]):
                return
            time.sleep(0.02)
        raise SystemExit("no socket of the road " + road)

    def rows():
        conn = Unix("/run/sealab/sealab.sock")
        conn.request("POST", "/telemetry/read/Usage", "{}", {"content-type": "application/json"})
        answer = conn.getresponse()
        data = answer.read()
        if answer.status != 200:
            raise SystemExit("Usage: %d %s" % (answer.status, data))
        return json.loads(data)["rows"]

    def total():
        return sum(row["calls"] for row in rows())

    mode, args = sys.argv[1], sys.argv[2:]
    if mode == "count":
        road, n = args[0], int(args[1])
        ready(road)
        delays = []
        for i in range(n):
            seen = total()
            call(road).read()
            end = time.monotonic()
            # A call with no row after 10 s is lost: its wait is no delay.
            while time.monotonic() - end < 10:
                if total() > seen:
                    delays.append((time.monotonic() - end) * 1000)
                    break
                time.sleep(0.01)
        print("lost: %d of %d calls have no row after 10 s" % (n - len(delays), n))
        if delays:
            print("delay to the row, ms: median %.1f worst %.1f of %d" % (statistics.median(delays), max(delays), len(delays)))
        print("rows:", json.dumps([{k: v for k, v in row.items() if k not in ("first", "last", "path")} for row in rows()]))
    elif mode == "latency":
        n = int(args[0])
        ready("branch")
        times = {"main": [], "branch": []}
        for i in range(n):
            for road in (("main", "branch") if i % 2 == 0 else ("branch", "main")):
                start = time.perf_counter()
                answer = call(road)
                times[road].append((time.perf_counter() - start) * 1000)
                answer.read()
        for road, got in times.items():
            print("%s: connect to first byte, ms: median %.2f worst %.2f of %d, on %d processors" % (road, statistics.median(got), max(got), n, os.cpu_count()))
    elif mode == "stream":
        seconds = int(args[0])
        ready("branch")

        def one(road):
            start, done = time.monotonic(), False
            try:
                answer = call(road, "seconds=%d" % seconds)
                while True:
                    line = answer.readline()
                    if not line:
                        break
                    done = done or line.startswith(b"event: message_stop")
            except (OSError, http.client.HTTPException) as error:
                print("%s: %r" % (road, error))
            print("%s: %s after %.1f s of %d" % (road, "whole" if done else "cut", time.monotonic() - start, seconds), flush=True)

        threads = [threading.Thread(target=one, args=(road,)) for road in ROADS]
        for t in threads:
            t.start()
        print("streaming", flush=True)
        for t in threads:
            t.join()
        for road in ROADS:
            try:
                call(road).read()
                print("%s: a call after the restart answers" % road)
            except (OSError, http.client.HTTPException, SystemExit) as error:
                print("%s: a call after the restart fails: %r" % (road, error))
    elif mode == "flood":
        road, size = args[0], int(args[1])
        ready(road)
        print("ready", flush=True)
        time.sleep(10)
        start, got = time.monotonic(), 0
        answer = call(road, "bytes=%d" % size)
        while True:
            part = answer.read(1 << 16)
            if not part:
                break
            got += len(part)
        print("done %d bytes in %.1f s" % (got, time.monotonic() - start), flush=True)
        time.sleep(30)
  '';
in
pkgs.testers.runNixOSTest {
  name = "sealab-calls";

  nodes.host = {
    imports = [ self.nixosModules.default ];
    virtualisation.memorySize = 8192;
    virtualisation.diskSize = 16384;
    virtualisation.cores = 4;
    virtualisation.podman.enable = true;
    environment.systemPackages = [ pkgs.python3 ];
    systemd.targets.network-online.wantedBy = [ "multi-user.target" ];
    services.sealab.enable = true;
    services.sealab.tetherPackage = packages.sealab-tether;
    services.sealab.images.model = modelImage;
    services.sealab.realms.work = {
      bind = [
        "/telemetry/write"
        "/telemetry/read"
      ];
      images = [
        "base"
        "model"
      ];
      attrs."sealab.telemetry/facts" = "enabled";
      daemons.model = {
        image = "model";
        serve = [ "model" ];
        args = [
          "--name"
          "model"
        ];
      };
    };
  };

  testScript = ''
    import json
    import shlex
    import time

    ENV = "export XDG_RUNTIME_DIR=/run/user/$(id -u); "

    def sh(command):
        return host.succeed("su - sealab -c " + shlex.quote(ENV + command))

    def sealab(args):
        return sh("sealab " + args)

    def task(args, realm="work"):
        return sealab(f'task run --realm {realm} base -- python3 -I -c "$(cat ${client})" {args}')

    def detached(args, realm="work"):
        return sealab(f'task run --detach --realm {realm} base -- {args}').split()[-1]

    def measure(name, text):
        for line in text.strip().splitlines():
            print(f"MEASURE {name}: {line}")

    def pid_of_tether(id):
        unit = sh(f"systemctl --user list-units --plain --no-legend 'sealab-realm-*{id}.service'").split()[0]
        return sh(f"systemctl --user show -p MainPID --value {unit}").strip()

    def seat(id):
        status = host.succeed(f"cat /proc/{pid_of_tether(id)}/status")
        return " ".join(" ".join(line.split()) for line in status.splitlines() if line.startswith(("VmRSS", "VmData", "Threads")))

    def seats(road):
        for names in (0, 10, 100):
            id = detached("sleep 600", realm=f"n{names}")
            time.sleep(3)
            held = sh(f"ls $XDG_RUNTIME_DIR/sealab/realms/{id}/call 2>/dev/null | wc -l").strip()
            measure("6 the seat", f"{road}, a realm of {names} names, {held} sockets: {seat(id)}")
            sealab(f"task stop --realm n{names} {id}")

    def ticks(pids):
        out = {}
        for name, pid in pids.items():
            fields = host.succeed(f"cat /proc/{pid}/stat").rsplit(")", 1)[1].split()
            out[name] = int(fields[11]) + int(fields[12])
        return out

    start_all()
    host.wait_for_unit("multi-user.target")
    host.wait_until_succeeds("su - sealab -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); sealab realm show work'", timeout=300)
    measure("0 the machine", "processors " + host.succeed("nproc"))
    for names in (0, 10, 100):
        binds = " ".join(f"--bind /x{i}=/telemetry/write" for i in range(names))
        sealab(f"realm new n{names} --image base {binds}")

    unit = "/var/lib/sealab/.config/containers/systemd/sealab-linker.container"

    def restart_linker(edit):
        host.succeed(f"cp --remove-destination $(readlink -f {unit}) {unit}.new && mv {unit}.new {unit} && chmod u+w {unit} && sed -i '{edit}' {unit} && chown -h sealab {unit}")
        sh("systemctl --user daemon-reload && systemctl --user restart sealab-linker.service")

    with subtest("the seat with no sockets of calls"):
        restart_linker("s|^Exec=linker .*|& --calls=false|")
        seats("main")

    with subtest("the Linker takes --calls"):
        restart_linker("s| --calls=false$| --calls|")
        host.wait_until_succeeds("su - sealab -c " + shlex.quote(ENV + 'sealab task run --realm work base -- python3 -I -c "$(cat ${client})" count branch 1'), timeout=300)

    with subtest("the seat with the sockets of calls"):
        seats("branch")

    with subtest("1: calls, tokens and model, and the delay to the row"):
        rows = {}
        for road in ("main", "branch"):
            out = task(f"count {road} 10")
            measure(f"1 {road}", out)
            rows[road] = [line for line in out.splitlines() if line.startswith("rows:")]
        assert len(rows["main"]) == 1 and rows["main"] == rows["branch"], f"Usage differs by road: {rows}"

    with subtest("2: the spans of one call"):
        for road in ("main", "branch"):
            id = detached(f'python3 -I -c "$(cat ${client})" count {road} 1', realm="work")
            sealab(f"task wait --realm work --for 2m {id}")
            time.sleep(3)
            view = json.loads(sealab(f"view task --json --realm work {id}"))
            measure(f"2 {road}, view task", "\n".join(json.dumps(row) for row in view["spans"]))
            for trace in sorted({row["trace_id"] for row in view["spans"] if "trace_id" in row}):
                measure(f"2 {road}, Trace {trace}", sealab(f"service call /telemetry/read/Trace trace_id={trace} 2>&1 || true"))
        measure("2 view service model", sealab("view service --json --realm work model 2>&1 || true"))

    with subtest("3: a restart of the Linker under a stream"):
        id = detached('python3 -I -c "$(cat ${client})" stream 25')
        host.wait_until_succeeds("su - sealab -c " + shlex.quote(ENV + f"sealab task output --realm work {id} | grep -q streaming"), timeout=60)
        time.sleep(5)
        sh("systemctl --user restart sealab-linker.service")
        sealab(f"task wait --realm work --for 3m {id}")
        measure("3 restart", sealab(f"task output --realm work {id}"))

    with subtest("4: from connect to the first byte"):
        measure("4 latency", task("latency 100"))

    with subtest("5: processor time for 1 GB through one connection"):
        hz = int(host.succeed("getconf CLK_TCK"))
        linker = host.succeed("pgrep -u sealab -f '^[^ ]*sealab linker ' | head -1").strip()
        service = host.succeed("pgrep -u sealab -f '^[^ ]*sealab-svc-llama' | head -1").strip()
        for turn, road in enumerate(("main", "branch", "branch", "main")):
            id = detached(f'python3 -I -c "$(cat ${client})" flood {road} 1000000000')
            output = "su - sealab -c " + shlex.quote(ENV + f"sealab task output --realm work {id}")
            host.wait_until_succeeds(output + " | grep -q ready", timeout=60)
            pids = {"linker": linker, "tether": pid_of_tether(id), "service": service}
            before = ticks(pids)
            host.wait_until_succeeds(output + " | grep -q done", timeout=600)
            after = ticks(pids)
            spent = " ".join(f"{name} {(after[name] - before[name]) / hz:.2f}s" for name in pids)
            done = [l for l in sealab(f"task output --realm work {id}").splitlines() if l.startswith("done")]
            measure("5 cpu", f"run {turn} {road}: {spent}; {done[0]}")
            sealab(f"task stop --realm work {id}")

    with subtest("7: a restart of the Linker under sealab service call"):
        body = {"model": "stand-in-1", "max_tokens": 8, "stream": True, "messages": [{"role": "user", "content": "seconds=25"}]}
        id = detached("sealab service call model/Messages " + shlex.quote(json.dumps(body)))
        try:
            host.wait_until_succeeds("su - sealab -c " + shlex.quote(ENV + f"sealab task output --realm work {id} | grep -q content_block_delta"), timeout=60)
        except Exception:
            measure("7 service call", "no first event; the task: " + sealab(f"task show --realm work {id} 2>&1 || true")[-800:] + "\noutput:\n" + sealab(f"task output --realm work {id} 2>&1 || true")[-2000:])
            raise
        time.sleep(5)
        sh("systemctl --user restart sealab-linker.service")
        sealab(f"task wait --realm work --for 3m {id} || true")
        out = sealab(f"task output --realm work {id} 2>&1 || true")
        whole = "event: message_stop" in out
        measure("7 service call", "whole" if whole else "cut:\n" + out[-2000:])

    with subtest("what the units said"):
        measure("journal", sh("journalctl --user -u sealab-linker.service -o cat | grep -iE 'tether|connection|first line' | tail -20 || true"))
  '';
}
