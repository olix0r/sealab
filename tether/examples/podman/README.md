# One container behind `sealab-tether up`, with podman

Run these commands as a regular user from `tether/`.

Create the two namespaces and wait for the `ready` line:

```
podman unshare sealab-tether up --allow 'out tls to example.com:443' --at "$XDG_RUNTIME_DIR/task"
```

In a second terminal, start the container:

```
podman run --rm \
    --network="ns:$XDG_RUNTIME_DIR/task" \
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
| `--rm` | Without this option, the container remains and would start again on the same path, with no namespace there or with the task's namespace of another `sealab-tether up`. |
| `--network` | The task's namespace is the container's only network. Another interface is a way past the gate. |
| `--dns` | The gate answers DNS queries at this address. |
| `--dns-search` | Without this option, the container gets the host's search domains. |
| `--hosts-file` | Without this option, the container gets a copy of the host's hosts file. Podman still adds `host.containers.internal` with an address of the host, which sealab-tether refuses. |
| `--userns=host` | The container stays in podman's user namespace, which owns the two namespaces. Podman does not start a container on the path in another user namespace. |
| `--pid=private` | The container's root has the same UID as sealab-tether's processes. In the same process namespace, the container's root could signal those processes. |
| `--ipc=private` | Shared memory and message queues reach other processes in the same IPC namespace. |
| `--cap-drop` | These capabilities let a container change its addresses and routes, write any source address, or enter a namespace. It is believed, and not tried, that with `NET_ADMIN` a container can also make an interface in the tether's namespace. No capability of the task reaches the table, which drops a packet whose source is not the task's address. |
| `--security-opt=no-new-privileges` | No program in the image gives back a capability. |
| `--security-opt=seccomp` | The profile blocks the socket families and keyring that bypass the table. |
| `--ulimit` | Open file descriptors in flight count per user. With more than a quarter of sealab-tether's limit, the container can stop sealab-tether from passing sockets. |

Do not add `--privileged`, `--cap-add`, `--restart`, `--pod`, or `-d`.
`--privileged` removes the seccomp profile and exposes the host's devices.
With `--restart`, `--pod`, or `-d`, a container can outlive its `sealab-tether up` and join the task's namespace of another.

Anything you add with `--volume`, `--mount`, or `--device` bypasses the table.
A host socket in a mounted directory provides a way out that does not appear in any allowance.
