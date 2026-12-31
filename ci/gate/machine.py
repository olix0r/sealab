# The script of the gate for the NixOS test driver, which gives it to a machine
# of nix/gate-machine.nix, whose one node is "host". It runs each batch of the
# suite as it comes, and writes what each test binary said. It judges nothing:
# ci/gate/machine.go does, and takes a missing output as a run that could not
# tell.
import json
import os
import pathlib
import shlex
import time

given = pathlib.Path(os.environ["GATE_IN"]) / "machine"
out = pathlib.Path(os.environ["GATE_OUT"])
path = "/run/wrappers/bin:/run/current-system/sw/bin:/usr/bin:/bin"

lower = "localhost/sealab-base-lower:dev"
ubuntu = "docker.io/library/ubuntu:24.04"


def tester(args, cwd="/", env={}):
    """The command that runs args as the tester, in a unit of its session."""
    command = [
        "runuser", "-u", "tester", "--",
        "env", "XDG_RUNTIME_DIR=/run/user/1000", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
        "systemd-run", "--user", "--quiet", "--pipe", "--wait", "--collect",
        "-p", "Delegate=yes", "--working-directory=" + cwd,
    ]
    for name, value in {"PATH": path, "HOME": "/home/tester", "USER": "tester", **env}.items():
        command += ["-E", name + "=" + value]
    return shlex.join(command + ["--"] + args)


copied = set()


def copy(name):
    """Puts the program name of the suite in the machine, once."""
    if name not in copied:
        host.copy_from_host(str(given / name), "/inputs/" + name)
        host.succeed("chmod 0755 " + shlex.quote("/inputs/" + name))
        copied.add(name)


def image(name):
    return host.execute(tester(["podman", "image", "exists", name]))[0] == 0


def build_images():
    """Builds the images that hold the programs of the commit, on the images of
    the operator. It returns the variables that name them."""
    if not (given / "bin" / "sealab").exists():
        return {}
    copy("bin/sealab")
    env = {}
    build = ["podman", "build", "--pull=never", "--network=none"]
    if image(ubuntu):
        files = "/inputs/src/images/sealab/"
        host.succeed(f"mkdir -p /inputs/sealab && cp /inputs/bin/sealab {files}sealab.py {files}sealab-agy-login /inputs/sealab/")
        # The first stage needs a shell alone, which ubuntu has too.
        host.succeed(tester(build + ["--from", ubuntu, "-t", "localhost/sealab:dev", "-f", files + "Containerfile", "/inputs/sealab"]))
        env["SEALAB_TEST_SEALAB_IMAGE"] = "localhost/sealab:dev"
    if image(lower):
        # The operator builds the lower stage, which needs the network. What
        # the Containerfile of the commit copies goes on top of it.
        text = host.succeed("cat /inputs/src/images/base/Containerfile")
        copies = [line for line in text.splitlines() if line.startswith("COPY ")]
        (out / "base").write_text("\n".join(["FROM " + lower] + copies) + "\n")
        host.copy_from_host(str(out / "base"), "/inputs/base/Containerfile")
        host.succeed("cp /inputs/bin/sealab /inputs/src/images/sealab/sealab.py /inputs/base/")
        host.succeed(tester(build + ["-t", "localhost/sealab-base:dev", "-f", "/inputs/base/Containerfile", "/inputs/base"]))
    return env


def test(package, binary, pattern, cwd, env, name):
    """Runs the tests of binary that pattern names, writes the output and the
    exit status to the files name, and returns the output."""
    args = ["go", "tool", "test2json", "-p", package, "/inputs/" + binary,
            "-test.v=test2json", "-test.paniconexit0", "-test.timeout=10m", "-test.run", pattern]
    env = {"GOTOOLCHAIN": "local", "GOPROXY": "off", **env}
    status, said = host.execute(tester(args, cwd, env) + " 2>&1", timeout=None)
    (out / "out" / (name + ".json")).write_text(said)
    (out / "out" / (name + ".status")).write_text(str(status))
    return said


def failed(said):
    """The tests at the top level that failed, when the binary came to its end."""
    events = [json.loads(line) for line in said.splitlines() if line.startswith("{")]
    if not any(e.get("Output") == "FAIL\n" and "Test" not in e for e in events):
        return []
    return [e["Test"] for e in events if e["Action"] == "fail" and "/" not in e.get("Test", "/")]


def run():
    """Boots the machine and runs each batch."""
    host.start()
    host.wait_for_unit("multi-user.target")
    host.wait_for_unit("user@1000.service")
    for archive in host.succeed("ls /images").split():
        if archive.endswith(".tar"):
            host.succeed(tester(["podman", "load", "-i", "/images/" + archive]), timeout=None)

    host.succeed("mkdir -p /inputs/bin /inputs/src")
    # The suite writes the source after its builds, which can take longer than the
    # boot. A suite that ends with no source writes "done" alone.
    while True:
        done = (given / "done").exists()
        if (given / "src.tar").exists():
            host.copy_from_host(str(given / "src.tar"), "/inputs/src.tar")
            host.succeed("tar -C /inputs/src -xf /inputs/src.tar")
            break
        if done:
            break
        time.sleep(1)
    host.succeed("chown -R tester /inputs")

    (out / "out").mkdir(exist_ok=True)
    images = None
    n = 1
    while True:
        # The suite writes "done" after its last batch.
        done = (given / "done").exists()
        batch = given / f"batch-{n}.json"
        if not batch.exists():
            if done:
                break
            time.sleep(1)
            continue
        batch = json.loads(batch.read_text())
        env = {name: "/inputs/" + value for name, value in batch["env"].items()}
        for name in set(batch["env"].values()):
            copy(name)
            # A program that does not start here is of a machine that is too old,
            # and not of the commit.
            status, said = host.execute(f"timeout 10 /inputs/{name} --help </dev/null 2>&1")
            if status in (126, 127):
                raise Exception(f"the machine cannot run {name}: build the machine again: {said}")
        if images is None:
            images = build_images()
        for i, t in enumerate(batch["tests"]):
            copy(t["binary"])
            args = (t["package"], t["binary"])
            cwd = "/inputs/src/" + t["dir"]
            said = test(*args, t["run"], cwd, {**env, **images}, f"{n}-{i}")
            # One more try for each failed test, alone, in the same machine.
            for name in failed(said):
                test(*args, f"^{name}$", cwd, {**env, **images}, f"{n}-{i}.again.{name}")
        n += 1


# A suite that skipped no test gives no batch, and the machine does not boot.
# The suite writes "done" after its last batch.
while True:
    done = (given / "done").exists()
    if (given / "batch-1.json").exists():
        run()
        break
    if done:
        break
    time.sleep(1)

(out / "finished").write_text("")
