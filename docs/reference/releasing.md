# A release

Two commands make and check the files and the images of a release for `linux/amd64`.

## The build image

`images/release/Containerfile` holds the toolchains, and the modules and crates of the lock files.
Its `ARG` lines give the versions and the sums of the toolchains.
Its build is the one step of a release build that needs a network:

```
podman build -t localhost/sealab-release:dev -f images/release/Containerfile .
```

## Build

`release/build OUT` takes a clean checkout of git, which can be read-only, and an `OUT` that is empty or not there.

podman does not make a missing directory for `-v`, so make `OUT` first, outside the checkout:

```
OUT=$(mktemp -d)
podman run --rm --network none -v "$PWD:/src:ro" -v "$OUT:/out" localhost/sealab-release:dev /src/release/build /out
```

Each program is static: `sealab-tether` holds glibc, `sealab-bridge` and `sealab-svc-telemetry` hold musl, and the others are Go alone.
glibc is under the LGPL 2.1, which gives a user the right to build the program with another glibc: this image and the source are enough for it.
`release/build` works in the directory of temporary files, `TMPDIR`, which holds the caches of Go and Cargo for the run.
VERSION is what `sealab version` prints: the tag of the commit, and with no tag a pseudo-version of Go.
Two runs of one commit, in one build of the image, are meant to give the same `SHA256SUMS`.

| File | Holds |
|---|---|
| `sealab-VERSION-linux-amd64.tar.gz` | `bin/sealab`, `bin/sealab-tether`, `bin/sealab-bridge`, `share/sealab/VERSION/sealab.oci.tar`, `share/sealab/VERSION/telemetry.oci.tar`, and the licenses in `share/doc/sealab/` |
| `sealab-svc-git-VERSION-linux-amd64.tar.gz` | `sealab-svc-git` and its licenses |
| `sealab-VERSION.cdx.json` | the list of parts, in the format CycloneDX 1.6: each binary with its modules or crates, their versions and sums |
| `images.txt` | the digest of each image's manifest, one line for each as `HEX  NAME` |
| `install.sh` | the copy of `site/install.sh` |
| `SHA256SUMS` | the sum of each file above |

`OUT/images/` holds the images, which are no files of the release:
`images/sealab.oci.tar`, `images/sealab-svc-telemetry.oci.tar`, `images/sealab-svc-anthropic.oci.tar`, `images/sealab-svc-openai.oci.tar`, `images/sealab-svc-antigravity.oci.tar`, `images/sealab-svc-items.oci.tar` and `images/sealab-bridge.oci.tar`.
The main archive holds the bytes of the first two, so an install needs no registry.
A release has each image on `ghcr.io`, as `ghcr.io/olix0r/NAME:VERSION`, with no tag `latest`.

An image is from scratch and holds its program, and `THIRD-PARTY`, the licenses of what is in the program; that of `sealab` also has the files of `images/sealab/Containerfile`.
No image holds a file of certificate authorities, so a service that calls a provider needs the host's bundle in its container; the program `sealab-bridge` holds its own authorities.
Each image has the labels `org.opencontainers.image.source`, `org.opencontainers.image.version` and `org.opencontainers.image.revision`.
`podman load -i FILE` gives the name `localhost/NAME:VERSION`.

The git service needs git and the client of SSH, so a release has no image of it.
`images/svc-git/Containerfile` builds one from a directory that holds the binary `sealab-svc-git`.

## Publish

A tag `v*` that is pushed starts `.github/workflows/release.yml`.
It builds, and compares the sum of `SHA256SUMS` with that in the tag's message.
The message holds a line `SHA256SUMS: HEX`, where HEX is the SHA-256 of the file `SHA256SUMS` of a build of the tagged commit.
The workflow fails without that line.
It then pushes each image to `ghcr.io`, fails when the registry gives another digest than `images.txt`, attests the files, the images and the list of parts, and publishes the release last.
Run a failed job again.
A run by hand builds only.

To make the tag, first commit the version (`docs/reference/building.md`, "A version").
Then check out that commit, with no change, and build the image of "The build image".
Make a tag before the build, because the build takes VERSION from it:

```
git tag v0.1.0
```

Run the commands of "Build".
In the same shell, put the sum in the tag's message, and push the tag:

```
git tag -f -a v0.1.0 -m v0.1.0 -m "SHA256SUMS: $(sha256sum < "$OUT/SHA256SUMS" | cut -d' ' -f1)"
git push REMOTE v0.1.0
```

Here `v0.1.0` stands for the version, and `REMOTE` for the remote of the repository on GitHub.

A release relies on two settings of the repository:

- Immutable releases, which must be on before the tag.
- Private vulnerability reporting, which `SECURITY.md` names.

GitHub starts each new package private.
After the first release with a new image, the operator makes the package of that image public by hand, once.

## Check a file and an image of a release

```
gh attestation verify FILE --repo olix0r/sealab
gh attestation verify oci://ghcr.io/olix0r/NAME:VERSION --repo olix0r/sealab
```

`FILE` is a file that `SHA256SUMS` lists, and `NAME` is that of an image.
`SHA256SUMS` itself has no attestation.

## Look for vulnerabilities

Run `release/check OUT` in the same image with a network, in the checkout of the release.
Its answer changes with the day, so it is no file of the release:

```
podman run --rm -v "$PWD:/src:ro" -v "$OUT:/out:ro" localhost/sealab-release:dev /src/release/check /out
```

It runs `govulncheck` on each Go binary of the files and the images, and asks `api.osv.dev` for the advisories of RustSec on `bridge/Cargo.lock` and `tether/Cargo.lock`.
It fails for a Go vulnerability that a binary calls, and for each vulnerability of a crate that a binary holds.
It says whether SQLite in the telemetry service is the newest release, and does not fail for that.

## The branch `stable`

`stable` names the commit of the newest release that is no candidate, and a Nix profile of `github:olix0r/sealab/stable` follows it.
Move it to the commit of the tag after the files of the release are public.
A release candidate does not move it.
