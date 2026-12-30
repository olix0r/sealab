# One container behind `sealab-tether up`, with podman

Run these commands as a regular user from `tether/`.

Create the island and wait for the `ready` line:

```
podman unshare sealab-tether up --allow 'out tls to example.com:443' --at "$XDG_RUNTIME_DIR/island"
```

In a second terminal, start the container:

```
podman run --rm \
    --network="ns:$XDG_RUNTIME_DIR/island" \
    --dns=10.255.255.1 \
    --dns-search=. \
    --hosts-file=none \
    --userns=host \
    --pid=private \
    --ipc=private \
    --cap-drop=NET_ADMIN,NET_RAW,SYS_ADMIN \
    --security-opt=no-new-privileges \
    --security-opt=seccomp=examples/podman/seccomp.json \
    --ulimit=nofile="$(($(ulimit -Hn) / 4))" \
    docker.io/curlimages/curl -sS https://example.com/
```

When the container exits, stop `sealab-tether up` with Ctrl-C.
If `sealab-tether up` exits first, stop the container.

| Option | Reason |
|---|---|
| `--rm` | Without this option, the container remains and would start again on the same path, without an island or behind another island. |
| `--network` | The island is the container's only network. Another interface is a way past the gate. |
| `--dns` | The gate answers DNS queries at this address. |
| `--dns-search` | Without this option, the container gets the host's search domains. |
| `--hosts-file` | Without this option, the container gets a copy of the host's hosts file. Podman still adds `host.containers.internal` with an address of the host, which sealab-tether refuses. |
| `--userns=host` | The container stays in podman's user namespace, which owns the island. Podman does not start a container on the path in another user namespace. |
| `--pid=private` | The container's root has the same UID as sealab-tether's processes. In the same process namespace, the container's root could signal those processes. |
| `--ipc=private` | Shared memory and message queues reach other processes in the same IPC namespace. |
| `--cap-drop` | These capabilities let a container change the island's table, forge a source, or enter a namespace. |
| `--security-opt=no-new-privileges` | No program in the image gives back a capability. |
| `--security-opt=seccomp` | The profile blocks the socket families and keyring that bypass the island. |
| `--ulimit` | Open file descriptors in flight count per user. With more than a quarter of sealab-tether's limit, the container can stop sealab-tether from passing sockets. |

Do not add `--privileged`, `--cap-add`, `--restart`, `--pod`, or `-d`.
`--privileged` removes the seccomp profile and exposes the host's devices.
With `--restart`, `--pod`, or `-d`, a container can outlive its island and join another island.

Anything you add with `--volume`, `--mount`, or `--device` bypasses the island.
A host socket in a mounted directory provides a way out that does not appear in any allowance.
