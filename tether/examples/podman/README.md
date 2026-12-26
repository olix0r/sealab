# One container behind `sealab-tether up`, with podman

Run these commands as a plain user, from `tether/`.

Make the island, and wait for the line `ready`:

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

When the container ends, end `sealab-tether up` with Ctrl-C.
When `sealab-tether up` ends first, end the container.

| Option | Reason |
|---|---|
| `--rm` | A container that stays would start again on the same path, behind no island or behind another one. |
| `--network` | The island is the one network of the container: another interface is a way past the gate. |
| `--dns` | The gate answers DNS at this address. |
| `--dns-search` | Without it, the container gets the search domains of the host. |
| `--hosts-file` | Without it, the container gets a copy of the hosts file of the host. Podman still adds `host.containers.internal` with an address of the host, which sealab-tether refuses. |
| `--userns=host` | The container stays in podman's user namespace, which owns the island. Podman starts no container on the path in another one. |
| `--pid=private` | The container's root has the uid of sealab-tether's processes, and in their process namespace it could signal them. |
| `--ipc=private` | Shared memory and message queues reach the others in an IPC namespace. |
| `--cap-drop` | These capabilities change the island's table, forge a source, or enter a namespace. |
| `--security-opt=no-new-privileges` | No program of the image gives back a capability. |
| `--security-opt=seccomp` | The profile refuses the socket families and the keyring that pass beside the island. |
| `--ulimit` | Open descriptors in flight count for each user: with more than a quarter of sealab-tether's limit, the container can stop sealab-tether's passing of sockets. |

Do not add `--privileged`, `--cap-add`, `--restart`, `--pod` or `-d`.
`--privileged` takes the seccomp profile away and gives the devices of the host.
With the last three, a container can outlive its island and join another one.

What you add with `--volume`, `--mount` or `--device` passes beside the island.
A socket of the host in a mounted directory is a way out that no allowance names.
